// Package oauth is the OAuth 2.1 authorization server for MCP clients: metadata,
// dynamic registration, client ID metadata documents, PKCE (S256 only) and
// refresh-token rotation. People sign in upstream or with a password or API key
// through the sign-in host; a grant approved with a key takes its scopes,
// restriction and lifetime. The admin scope is never granted.
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/cookie"
	"github.com/PeterBooker/kazari/internal/fetch"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/user"
)

const (
	KindAccess  = "access"
	KindRefresh = "refresh"
)

const (
	ActionGrant  = "oauth.grant"
	ActionRevoke = "oauth.revoke"
)

// ReasonRefreshReplay marks an ActionRevoke the server made itself after a rotated refresh token was presented again.
const ReasonRefreshReplay = "refresh_replay"

var (
	ErrNotFound = errors.New("oauth: not found")
	ErrCodeUsed = errors.New("oauth: authorization code already used")
	// ErrClientLimit: a new client was refused because Options.MaxUnusedClients clients have no grant.
	ErrClientLimit = errors.New("oauth: too many clients without a grant")
)

type Client struct {
	ID           string
	Name         string
	RedirectURIs []string
	CreatedAt    time.Time
	FetchedAt    *time.Time // CIMD cache time, nil for DCR clients
	GrantedAt    *time.Time // when the client first completed a grant; nil until then
}

type Request struct {
	ID               string
	ClientID         string
	RedirectURI      string
	Scopes           []string
	CodeChallenge    string
	Resource         string
	ClientState      string
	Nonce            string
	UpstreamState    string
	UpstreamVerifier string
	UserHandle       string // bound at callback; "" until then
	ExpiresAt        time.Time
}

type Code struct {
	Hash          string
	ClientID      string
	UserHandle    string
	Scopes        []string
	RedirectURI   string
	CodeChallenge string
	Resource      string
	KeyPrefix     string // the API key that approved it; "" after an identity-provider sign-in
	ExpiresAt     time.Time
	UsedAt        *time.Time
	FamilyID      int64 // the token family it was exchanged for; 0 until then
}

type Token struct {
	ID         int64
	Hash       string
	Kind       string // KindAccess | KindRefresh
	ClientID   string
	UserHandle string
	Scopes     []string
	Resource   string
	KeyPrefix  string // the API key that approved the grant; "" after an identity-provider sign-in
	CreatedAt  time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	ReplacedBy *int64 // refresh tokens: the refresh token that replaced this one
	FamilyID   int64  // id of the first refresh token of the chain
}

type Store interface {
	// UpsertClient never replaces GrantedAt.
	UpsertClient(ctx context.Context, c *Client) error
	// AddClient is UpsertClient for clients anyone can create: when maxUnused clients
	// have no grant it stores nothing and returns ErrClientLimit, atomically.
	AddClient(ctx context.Context, c *Client, maxUnused int) error
	GetClient(ctx context.Context, id string) (*Client, error)
	// DeleteUnusedClients removes clients that never completed a grant and have no
	// pending request or code.
	DeleteUnusedClients(ctx context.Context, before time.Time) (int, error)

	CreateRequest(ctx context.Context, r *Request) error
	GetRequest(ctx context.Context, id string) (*Request, error)
	// BindRequest returns ErrNotFound when the request is missing or bound.
	BindRequest(ctx context.Context, id, handle string) error
	// DeleteRequest of a missing request is not an error.
	DeleteRequest(ctx context.Context, id string) error

	CreateCode(ctx context.Context, c *Code) error
	// ConsumeCode returns ErrNotFound for an unknown code and ErrCodeUsed, still
	// with the code, for a second use, so the caller can revoke what the first obtained.
	ConsumeCode(ctx context.Context, hash string, at time.Time) (*Code, error)
	LinkCodeFamily(ctx context.Context, hash string, familyID int64) error

	// CreateTokens sets both IDs and FamilyID (the refresh token's id) and marks the client granted.
	CreateTokens(ctx context.Context, access, refresh *Token) error
	// GetToken returns revoked and expired tokens too.
	GetToken(ctx context.Context, hash string) (*Token, error)
	// Rotate atomically revokes the live refresh token oldID and stores the new
	// pair in its family. ErrNotFound when oldID is missing, revoked or already rotated.
	Rotate(ctx context.Context, oldID int64, at time.Time, access, refresh *Token) error
	// Reissue stores another pair in the family of the rotated refresh token oldID,
	// for a client that never got the answer, without touching the pair that answer
	// held. Only while the family is exactly as that rotation left it: oldID
	// rotated after since, its successor live (at refresh.CreatedAt) and still the
	// newest, and no reissue for oldID before. ErrNotFound otherwise, storing nothing.
	Reissue(ctx context.Context, oldID int64, since time.Time, access, refresh *Token) error
	RevokeFamily(ctx context.Context, familyID int64, at time.Time) error
	// ListGrants returns the newest live refresh token of each family; its FamilyID names the grant.
	ListGrants(ctx context.Context, handle string, now time.Time) ([]Token, error)
	// RevokeGrant returns the handle of the person it belongs to; ErrNotFound for a
	// family that never held a refresh token.
	RevokeGrant(ctx context.Context, familyID int64, at time.Time) (handle string, err error)
	// RevokeAllForUser also deletes the user's browser sessions.
	RevokeAllForUser(ctx context.Context, handle string, at time.Time) error
	DeleteExpired(ctx context.Context, now time.Time) (int, error)
}

type IdentityProvider interface {
	AuthURL(state, nonce, codeChallenge string) string
}

type Users interface {
	// ActiveUser returns user.ErrNotFound for an unknown or disabled person.
	ActiveUser(ctx context.Context, handle string) (*user.User, error)
}

// Keys checks API keys on every use of a grant approved with one.
type Keys interface {
	KeyStatus(ctx context.Context, prefix string) (user.KeyStatus, error)
}

type SignIn interface {
	Mount(mux *http.ServeMux, requests signin.Requests)
	Passwords() bool
	Session(r *http.Request) (*signin.Session, error)
	ShowRequestForm(w http.ResponseWriter, r *http.Request, f signin.RequestForm)
	Unavailable(w http.ResponseWriter, r *http.Request) bool
	// ServeCallback finishes a sign-in whose state starts with signin.StatePrefix.
	ServeCallback(w http.ResponseWriter, r *http.Request)
	// Identify: when ok is false it has answered, with again as its advice; refused
	// runs first when the person is not admitted.
	Identify(w http.ResponseWriter, r *http.Request, nonce, verifier, again string, refused func()) (*user.User, bool)
	CheckKey(ctx context.Context, key string) (auth.Principal, error)
}

// Users is required, and SignIn for Handler. Without Keys, grants approved with a key stop working.
type Deps struct {
	Users  Users
	Keys   Keys
	IdP    IdentityProvider
	SignIn SignIn
	Audit  audit.Recorder
}

type Options struct {
	Issuer string // e.g. https://mcp.art.example.com
	// Resource is the MCP URL as clients enter it.
	Resource string
	// Zero means the Default*TTL. ClientTTL is how long a client that completes no grant is kept.
	AccessTTL, RefreshTTL, RequestTTL, CodeTTL, ClientTTL time.Duration
	// RefreshReuseWindow is how long after rotation a refresh token is accepted once
	// more, for a client that never got the answer; 0 never does.
	RefreshReuseWindow time.Duration
	MaxUnusedClients   int
	// Scopes defaults to auth.MemberScopes; auth.ScopeAdmin is dropped so a client an admin approves cannot open the admin host.
	Scopes    []string
	Now       func() time.Time
	Logger    *slog.Logger
	Fetch     *fetch.Observer
	Telemetry instrument.Providers
	// HTTPClient default times out after 10 s and dials public addresses only.
	HTTPClient      *http.Client
	InsecureCookies bool
}

const (
	DefaultAccessTTL  = time.Hour
	DefaultRefreshTTL = 90 * 24 * time.Hour
	DefaultRequestTTL = 10 * time.Minute
	DefaultCodeTTL    = 5 * time.Minute
	DefaultClientTTL  = 24 * time.Hour
)

// DefaultMaxUnusedClients with maxRedirectURIs of maxRedirectURILen bounds what
// anonymous callers keep in the database to about 400 MiB of redirect URIs, or
// 2.4 GiB at worst: stored JSON escapes & < > to six bytes.
const DefaultMaxUnusedClients = 10_000

type Service struct {
	store   Store
	users   Users
	keys    Keys
	idp     IdentityProvider
	signIn  SignIn
	audit   audit.Recorder
	opts    Options
	origin  string // of the issuer
	now     func() time.Time
	log     *slog.Logger
	client  *http.Client
	cookies cookie.Host
	pages   *signin.Pages
	tracer  trace.Tracer
	m       metrics
}

var _ auth.Authenticator = (*Service)(nil)

func New(store Store, d Deps, opts Options) *Service {
	if d.Audit == nil {
		d.Audit = audit.Nop{}
	}
	opts.Issuer = strings.TrimSuffix(opts.Issuer, "/")
	if opts.AccessTTL <= 0 {
		opts.AccessTTL = DefaultAccessTTL
	}
	if opts.RefreshTTL <= 0 {
		opts.RefreshTTL = DefaultRefreshTTL
	}
	if opts.RequestTTL <= 0 {
		opts.RequestTTL = DefaultRequestTTL
	}
	if opts.CodeTTL <= 0 {
		opts.CodeTTL = DefaultCodeTTL
	}
	if opts.ClientTTL <= 0 {
		opts.ClientTTL = DefaultClientTTL
	}
	if opts.MaxUnusedClients <= 0 {
		opts.MaxUnusedClients = DefaultMaxUnusedClients
	}
	opts.Scopes = slices.DeleteFunc(slices.Clone(opts.Scopes), func(sc string) bool { return sc == auth.ScopeAdmin })
	if len(opts.Scopes) == 0 {
		opts.Scopes = slices.Clone(auth.MemberScopes)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: cimdTimeout, Transport: opts.Fetch.Transport(fetch.Transport())}
	}
	var origin string
	if u, err := url.Parse(opts.Issuer); err == nil && u.Host != "" {
		origin = strings.ToLower(u.Scheme + "://" + u.Host)
	}
	return &Service{
		store: store, users: d.Users, keys: d.Keys, idp: d.IdP, signIn: d.SignIn, audit: d.Audit, opts: opts, origin: origin,
		now: opts.Now, log: opts.Logger, client: opts.HTTPClient, cookies: cookie.Host{Insecure: opts.InsecureCookies},
		pages:  signin.NewPages(origin, templateFS, "templates/consent.html"),
		tracer: opts.Telemetry.Tracer(scope), m: newMetrics(opts.Telemetry.Meter(scope)),
	}
}

// Authenticate yields auth.ErrInvalidToken for unknown, revoked or expired
// tokens, disabled users and grants whose approving key is no longer active, so
// auth.Chain moves on. Scopes are capped at the offered ones and the user's
// current role, never admin. KeyID names the grant, stable across refreshes.
func (s *Service) Authenticate(ctx context.Context, token string) (auth.Principal, error) {
	if len(token) != tokenLen {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	t, err := s.store.GetToken(ctx, hashSecret(token))
	if errors.Is(err, ErrNotFound) {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	if err != nil {
		return auth.Principal{}, fmt.Errorf("oauth: authenticate: %w", err)
	}
	if t.Kind != KindAccess || t.RevokedAt != nil || !s.now().Before(t.ExpiresAt) {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	u, err := s.users.ActiveUser(ctx, t.UserHandle)
	if errors.Is(err, user.ErrNotFound) {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	if err != nil {
		return auth.Principal{}, fmt.Errorf("oauth: authenticate: %w", err)
	}
	key, err := s.approvingKey(ctx, t.KeyPrefix, t.UserHandle)
	if err != nil {
		return auth.Principal{}, fmt.Errorf("oauth: authenticate: %w", err)
	}
	if !key.live {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	// Capping at Options.Scopes also strips admin from tokens issued before admin
	// was dropped. The restriction is read from the key on every request, so the
	// grant is never wider than the key is now.
	return auth.Principal{
		Handle:     u.Handle,
		Role:       string(u.Role),
		Scopes:     intersect(intersect(t.Scopes, s.opts.Scopes), user.ScopesFor(u)),
		Source:     auth.SourceOAuth,
		KeyID:      fmt.Sprintf("oauth:%d", t.FamilyID),
		QuotaBytes: u.QuotaBytes,
		ClientID:   t.ClientID,
		Slugs:      key.slugs,
		ExpiresAt:  key.expires,
	}, nil
}

func (s *Service) Recognize(token string) (string, bool) {
	if len(token) != tokenLen {
		return "", false
	}
	_, err := base64.RawURLEncoding.DecodeString(token)
	return auth.SourceOAuth, err == nil
}

type keyState struct {
	live    bool       // the key is active and belongs to the credential's user
	expires *time.Time // nil when it never expires
	slugs   []string   // its restriction, empty when it has none
}

// approvingKey: prefix "" (an identity-provider sign-in) is live and unbounded;
// an unknown or inactive key, or one that is not handle's, is not live.
func (s *Service) approvingKey(ctx context.Context, prefix, handle string) (keyState, error) {
	if prefix == "" {
		return keyState{live: true}, nil
	}
	if s.keys == nil {
		return keyState{}, nil
	}
	st, err := s.keys.KeyStatus(ctx, prefix)
	if errors.Is(err, user.ErrKeyNotFound) {
		return keyState{}, nil
	}
	if err != nil {
		return keyState{}, err
	}
	if !st.Active || st.Handle != handle {
		return keyState{}, nil
	}
	return keyState{live: true, expires: st.ExpiresAt, slugs: st.Slugs}, nil
}

func (s *Service) GetClient(ctx context.Context, id string) (*Client, error) {
	return s.store.GetClient(ctx, id)
}

// ListGrants returns each grant as its newest live refresh token: CreatedAt is
// the last refresh, ExpiresAt when it lapses unless refreshed, FamilyID the
// number in the "oauth:<id>" credential of the audit log.
func (s *Service) ListGrants(ctx context.Context, handle string) ([]Token, error) {
	return s.store.ListGrants(ctx, handle, s.now())
}

func (s *Service) RevokeGrant(ctx context.Context, id int64) error {
	handle, err := s.store.RevokeGrant(ctx, id, s.now())
	if err != nil {
		return err
	}
	s.record(ctx, actorFrom(ctx, "admin"), ActionRevoke, handle, map[string]string{"grant": fmt.Sprint(id)})
	return nil
}

// RevokeAllForUser is wired to user.Options.OnDisable, so re-enabling a user does not restore them.
func (s *Service) RevokeAllForUser(ctx context.Context, handle string) error {
	if err := s.store.RevokeAllForUser(ctx, handle, s.now()); err != nil {
		return err
	}
	s.record(ctx, actorFrom(ctx, "admin"), ActionRevoke, handle, map[string]string{"user": handle})
	return nil
}

func (s *Service) Cleanup(ctx context.Context) (n int, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "oauth.cleanup")
	defer func() { instrument.End(span, err, "") }()
	now := s.now()
	n, err = s.store.DeleteExpired(ctx, now)
	if err != nil {
		return n, err
	}
	clients, err := s.store.DeleteUnusedClients(ctx, now.Add(-s.opts.ClientTTL))
	return n + clients, err
}

func (s *Service) record(ctx context.Context, actor, action, subject string, details map[string]string) {
	// A lost audit row must not fail the request.
	if err := s.audit.Record(ctx, audit.Event{At: s.now(), Actor: actor, Action: action, Subject: subject, Details: details}); err != nil {
		s.log.WarnContext(ctx, "oauth: audit", "action", action, "err", err)
	}
}

func actorFrom(ctx context.Context, fallback string) string {
	if p, ok := auth.FromContext(ctx); ok && p.Handle != "" {
		return p.Handle
	}
	return fallback
}

const secretBytes = 32

var tokenLen = base64.RawURLEncoding.EncodedLen(secretBytes)

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand panics rather than fail
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashSecret(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func s256(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func intersect(a, b []string) []string {
	out := []string{}
	for _, s := range a {
		if slices.Contains(b, s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
