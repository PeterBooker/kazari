// Package oidc is the OpenID Connect relying party behind oauth.IdentityProvider.
package oidc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/oauth2"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/fetch"
	"github.com/PeterBooker/kazari/internal/instrument"
)

const scope = "github.com/PeterBooker/kazari/internal/oidc"

var DefaultScopes = []string{gooidc.ScopeOpenID, "email", "profile"}

// googleHost: email_verified only proves past receipt of mail, and a consumer
// account on a work address stays verified after they leave, so a non-Google
// address counts as verified only when the hd claim equals its domain.
const googleHost = "accounts.google.com"

// Google's own domains carry no hd claim.
var googleConsumerDomains = []string{"gmail.com", "googlemail.com"}

// Single-tenant Entra apps get no email_verified, but the tenant's addresses are verified.
const entraHost = "login.microsoftonline.com"

// requestTimeout bounds each request: go-oidc fetches signing keys detached from
// the sign-in's context and later sign-ins wait on it, so only the client's
// timeout ends a fetch that never answers.
const requestTimeout = 10 * time.Second

type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	// https://mcp.<base>/oauth/callback.
	RedirectURL string
	Scopes      []string
	HTTPClient  *http.Client
	// For tests only.
	InsecureSkipIssuerCheck bool
	Telemetry               instrument.Providers
	Fetch                   *fetch.Observer
	// Offline requests a refresh token at every sign-in for Renew: offline_access, or
	// for Google, which refuses it, access_type=offline with prompt=consent (else
	// Google sends one only at the first sign-in).
	Offline bool

	timeout time.Duration
}

func (c Config) check() error {
	switch {
	case c.Issuer == "":
		return errors.New("oidc: issuer is required")
	case c.ClientID == "":
		return errors.New("oidc: client id is required")
	case c.RedirectURL == "":
		return errors.New("oidc: redirect URL is required")
	}
	return nil
}

type Provider struct {
	issuer   string
	oauth    oauth2.Config
	verifier *gooidc.IDTokenVerifier
	client   *http.Client
	tracer   trace.Tracer
	fetch    *fetch.Observer
	offline  bool
}

// New fails when the discovery document names a different issuer.
func New(ctx context.Context, cfg Config) (_ *Provider, err error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = DefaultScopes
	}
	if cfg.Offline && !issuerHost(cfg.Issuer, googleHost) && !slices.Contains(cfg.Scopes, offlineScope) {
		cfg.Scopes = append(slices.Clone(cfg.Scopes), offlineScope)
	}
	if cfg.HTTPClient == nil {
		if cfg.timeout <= 0 {
			cfg.timeout = requestTimeout
		}
		cfg.HTTPClient = &http.Client{Timeout: cfg.timeout, Transport: cfg.Fetch.Transport(http.DefaultTransport)}
	}
	ctx = gooidc.ClientContext(ctx, cfg.HTTPClient)
	if cfg.InsecureSkipIssuerCheck {
		ctx = gooidc.InsecureIssuerURLContext(ctx, cfg.Issuer)
	}
	tracer := cfg.Telemetry.Tracer(scope)
	ctx, span := instrument.StartChild(fetch.WithPurpose(ctx, fetch.PurposeOIDC), tracer, "oidc.discover")
	defer func() { instrument.End(span, err, "") }()
	start := time.Now()
	p, err := gooidc.NewProvider(ctx, cfg.Issuer)
	cfg.Fetch.Done(ctx, start, 0, errorType(err))
	if err != nil {
		return nil, fmt.Errorf("oidc: discover %s: %w", cfg.Issuer, err)
	}
	return &Provider{
		issuer: cfg.Issuer,
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.RedirectURL,
			Endpoint:     p.Endpoint(),
			Scopes:       cfg.Scopes,
		},
		verifier: p.Verifier(&gooidc.Config{
			ClientID:        cfg.ClientID,
			SkipIssuerCheck: cfg.InsecureSkipIssuerCheck,
		}),
		client:  cfg.HTTPClient,
		tracer:  tracer,
		fetch:   cfg.Fetch,
		offline: cfg.Offline,
	}, nil
}

// errorType: the libraries' errors carry no status, only whether it timed out.
func errorType(err error) string {
	if err == nil {
		return ""
	}
	return fetch.ErrorType(err)
}

func (p *Provider) Issuer() string { return p.issuer }

// AuthURL takes the S256 PKCE challenge.
func (p *Provider) AuthURL(state, nonce, codeChallenge string) string {
	opts := []oauth2.AuthCodeOption{
		gooidc.Nonce(nonce),
		oauth2.SetAuthURLParam("code_challenge", codeChallenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	}
	if p.offline && issuerHost(p.issuer, googleHost) {
		opts = append(opts, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
	}
	return p.oauth.AuthCodeURL(state, opts...)
}

// Exchange verifies the ID token's signature, issuer, audience, expiry and nonce;
// with Config.Offline the Identity carries the refresh token, if sent.
func (p *Provider) Exchange(ctx context.Context, code, nonce, codeVerifier string) (auth.Identity, error) {
	if code == "" {
		return auth.Identity{}, errors.New("oidc: callback has no code")
	}
	ctx = gooidc.ClientContext(fetch.WithPurpose(ctx, fetch.PurposeOIDC), p.client)
	tok, err := p.exchange(ctx, code, codeVerifier)
	if err != nil {
		return auth.Identity{}, fmt.Errorf("oidc: exchange code: %w", err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return auth.Identity{}, errors.New("oidc: token response has no id_token")
	}
	idt, err := p.verify(ctx, raw)
	if err != nil {
		return auth.Identity{}, fmt.Errorf("oidc: verify id token: %w", err)
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(nonce)) != 1 {
		return auth.Identity{}, errors.New("oidc: id token nonce does not match")
	}
	var c claims
	if err := idt.Claims(&c); err != nil {
		return auth.Identity{}, fmt.Errorf("oidc: id token claims: %w", err)
	}
	id := p.identity(idt.Issuer, idt.Subject, c)
	if p.offline {
		id.RefreshToken = tok.RefreshToken
	}
	return id, nil
}

const offlineScope = "offline_access"

// refusals are token endpoint errors saying the provider will not renew without
// the person: invalid_grant (RFC 6749) and the two with which Entra ID asks for
// the person instead.
var refusals = []string{"invalid_grant", "interaction_required", "consent_required"}

// clientErrors concern Kazari's own credentials, not any person.
var clientErrors = []string{"invalid_client", "unauthorized_client"}

const maxReason = 300

// Renew redeems a refresh token and returns the one to keep. The error is
// auth.ErrIdentityRefused (with the provider's code and first description line)
// when the provider refuses the token, auth.ErrIdentityProviderDown when it
// answers for nobody (unreachable, failing, or refusing the client's
// credentials), else the provider's answer to this request alone.
func (p *Provider) Renew(ctx context.Context, refreshToken string) (_ string, err error) {
	ctx = gooidc.ClientContext(fetch.WithPurpose(ctx, fetch.PurposeOIDC), p.client)
	ctx, span := instrument.StartChild(ctx, p.tracer, "oidc.renew")
	defer func() { instrument.End(span, err, "") }()
	start := time.Now()
	tok, err := p.oauth.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	p.fetch.Done(ctx, start, 0, errorType(err))
	if err == nil {
		return tok.RefreshToken, nil
	}
	re, ok := errors.AsType[*oauth2.RetrieveError](err)
	if !ok {
		return "", fmt.Errorf("oidc: renew: %w: %w", auth.ErrIdentityProviderDown, err)
	}
	// The response's body stays out of the error: it may be a page.
	answer := re.ErrorCode
	if answer == "" && re.Response != nil {
		answer = re.Response.Status
	}
	// Entra appends lines of trace ids to what it has to say.
	if line, _, _ := strings.Cut(strings.TrimSpace(re.ErrorDescription), "\n"); line != "" {
		answer += ": " + strings.TrimSpace(line)
	}
	if len(answer) > maxReason {
		answer = strings.ToValidUTF8(answer[:maxReason], "")
	}
	switch {
	case slices.Contains(refusals, re.ErrorCode):
		return "", fmt.Errorf("%w: %s", auth.ErrIdentityRefused, answer)
	case re.ErrorCode == "" || slices.Contains(clientErrors, re.ErrorCode) || re.Response == nil || re.Response.StatusCode >= 500:
		return "", fmt.Errorf("oidc: renew: %w: %s", auth.ErrIdentityProviderDown, answer)
	}
	return "", fmt.Errorf("oidc: renew: the provider answered %s", answer)
}

func (p *Provider) exchange(ctx context.Context, code, codeVerifier string) (_ *oauth2.Token, err error) {
	ctx, span := instrument.StartChild(ctx, p.tracer, "oidc.exchange")
	defer func() { instrument.End(span, err, "") }()
	start := time.Now()
	tok, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(codeVerifier))
	p.fetch.Done(ctx, start, 0, errorType(err))
	return tok, err
}

// verify: keys fetched when not cached show as a client span below it.
func (p *Provider) verify(ctx context.Context, raw string) (_ *gooidc.IDToken, err error) {
	ctx, span := instrument.StartChild(ctx, p.tracer, "oidc.verify")
	defer func() { instrument.End(span, err, errcode.Unauthorized) }()
	return p.verifier.Verify(ctx, raw)
}

type claims struct {
	Email             string    `json:"email"`
	EmailVerified     *flexBool `json:"email_verified"`
	Name              string    `json:"name"`
	PreferredUsername string    `json:"preferred_username"`
	HostedDomain      string    `json:"hd"`
}

// identity maps verified claims. Only for Entra does an email-like
// preferred_username stand in for a missing email and a missing email_verified
// count as verified; elsewhere preferred_username may be any string.
func (p *Provider) identity(issuer, subject string, c claims) auth.Identity {
	id := auth.Identity{Issuer: issuer, Subject: subject, Email: c.Email, Name: c.Name}
	entra := issuerHost(issuer, entraHost)
	if id.Email == "" && entra && strings.Contains(c.PreferredUsername, "@") {
		id.Email = c.PreferredUsername
	}
	switch {
	case c.EmailVerified != nil:
		id.EmailVerified = bool(*c.EmailVerified)
	default:
		id.EmailVerified = entra
	}
	if id.Email == "" {
		id.EmailVerified = false
	}
	if id.EmailVerified && issuerHost(issuer, googleHost) {
		_, domain, _ := strings.Cut(strings.ToLower(id.Email), "@")
		managed := c.HostedDomain != "" && strings.EqualFold(c.HostedDomain, domain)
		id.EmailVerified = managed || slices.Contains(googleConsumerDomains, domain)
	}
	return id
}

func issuerHost(issuer, host string) bool {
	u, err := url.Parse(issuer)
	return err == nil && strings.EqualFold(u.Hostname(), host)
}

// flexBool also accepts "true" and "false" strings, which some providers send.
type flexBool bool

func (b *flexBool) UnmarshalJSON(data []byte) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case bool:
		*b = flexBool(v)
	case string:
		*b = flexBool(strings.EqualFold(v, "true"))
	case nil:
		*b = false
	default:
		return fmt.Errorf("oidc: email_verified is %T, want a boolean", v)
	}
	return nil
}

var ErrUnavailable = errors.New("oidc: the identity provider has not been reached yet")

// Lazy is a Provider discovered once the provider answers, so the server starts
// while it is unreachable. Until then Ready returns ErrUnavailable. Safe for
// concurrent use.
type Lazy struct {
	cfg Config
	p   atomic.Pointer[Provider]

	mu      sync.Mutex // serialises discovery and guards lastErr
	lastErr error
}

// NewLazy checks cfg without network I/O.
func NewLazy(cfg Config) (*Lazy, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	return &Lazy{cfg: cfg}, nil
}

func (l *Lazy) Discover(ctx context.Context) error {
	if l.p.Load() != nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.p.Load() != nil {
		return nil
	}
	p, err := New(ctx, l.cfg)
	if err != nil {
		l.lastErr = err
		return err
	}
	l.lastErr = nil
	l.p.Store(p)
	return nil
}

// Ready returns ErrUnavailable with the last discovery error until discovery succeeds.
func (l *Lazy) Ready() error {
	if l.p.Load() != nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lastErr == nil {
		return ErrUnavailable
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, l.lastErr)
}

func (l *Lazy) Issuer() string { return l.cfg.Issuer }

// AuthURL returns "" before discovery; callers check Ready first.
func (l *Lazy) AuthURL(state, nonce, codeChallenge string) string {
	p := l.p.Load()
	if p == nil {
		return ""
	}
	return p.AuthURL(state, nonce, codeChallenge)
}

// Renew returns ErrUnavailable as auth.ErrIdentityProviderDown before discovery.
func (l *Lazy) Renew(ctx context.Context, refreshToken string) (string, error) {
	p := l.p.Load()
	if p == nil {
		return "", fmt.Errorf("%w: %w", auth.ErrIdentityProviderDown, ErrUnavailable)
	}
	return p.Renew(ctx, refreshToken)
}

func (l *Lazy) Exchange(ctx context.Context, code, nonce, codeVerifier string) (auth.Identity, error) {
	p := l.p.Load()
	if p == nil {
		return auth.Identity{}, ErrUnavailable
	}
	return p.Exchange(ctx, code, nonce, codeVerifier)
}
