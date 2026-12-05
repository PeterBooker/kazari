// Package auth defines who is calling (Principal), how a credential becomes
// a Principal (Authenticator) and the HTTP middleware that enforces it.
package auth

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/PeterBooker/kazari/internal/errcode"
)

// ScopeShare: visibility and share links. ScopeReview: comments. ScopeWrite: every other change short of deleting.
const (
	ScopeRead   = "artifacts:read"
	ScopeWrite  = "artifacts:write"
	ScopeShare  = "artifacts:share"
	ScopeReview = "artifacts:review"
	ScopeDelete = "artifacts:delete"
	ScopeAdmin  = "admin"
)

var AllScopes = []string{ScopeRead, ScopeWrite, ScopeShare, ScopeReview, ScopeDelete, ScopeAdmin}

var MemberScopes = []string{ScopeRead, ScopeWrite, ScopeShare, ScopeReview, ScopeDelete}

const (
	SourceAPIKey     = "api_key"
	SourceOAuth      = "oauth"
	SourceAdminToken = "admin_token"
	// SourceLocal is the admin Unix socket, whose file permissions stand in for a credential.
	SourceLocal = "local"
	// SourceSession is a browser sign-in at the dashboard or account page.
	SourceSession = "session"
)

// Chain tries the next authenticator only on this error.
var ErrInvalidToken = errcode.Shown(errcode.Unauthorized, "auth: invalid token", "invalid or expired token")

type Principal struct {
	Handle string
	// Admin is the admin role with an admin-scope credential; Role holds whatever the credential carries.
	Admin      bool
	Role       string
	Scopes     []string
	Source     string // SourceAPIKey | SourceOAuth | SourceAdminToken | SourceLocal | SourceSession
	KeyID      string // key prefix or token id, for audit and rate limiting
	QuotaBytes int64  // owner quota, 0 = unlimited
	// ClientID names the agent software, not the person.
	ClientID string
	// Slugs restrict the credential: an exact slug or a prefix ending in "*". Empty means no restriction.
	Slugs []string
	// KeyScopes are an API key's issued scopes, which Scopes holds as far as the owner's role allows; nil otherwise.
	KeyScopes []string
	// ExpiresAt is when the credential ends regardless of use: an API key's expiry, or that of the key an OAuth grant was approved with.
	ExpiresAt *time.Time
}

func (p Principal) HasScope(scope string) bool {
	return p.Admin || slices.Contains(p.Scopes, scope)
}

type Authenticator interface {
	Authenticate(ctx context.Context, token string) (Principal, error)
}

type AuthenticatorFunc func(ctx context.Context, token string) (Principal, error)

func (f AuthenticatorFunc) Authenticate(ctx context.Context, token string) (Principal, error) {
	return f(ctx, token)
}

type Identity struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	// RefreshToken renews the sign-in without the person; "" if none was asked for or sent.
	RefreshToken string
}

// Providers answer deletion, disablement, revoked sessions and re-sign-in policy alike, so what follows must be undone by a fresh sign-in. The wrapping error carries the provider's words.
var ErrIdentityRefused = errors.New("auth: the identity provider refused to renew the sign-in")

// Unreachable, failed, or refused Kazari's own credentials.
var ErrIdentityProviderDown = errors.New("auth: the identity provider gave no answer")

// Recognizer lets a refused token still be counted by credential type.
type Recognizer interface {
	Recognize(token string) (source string, ok bool)
}

// Returns "" when none recognises the form.
func CredentialType(a Authenticator, token string) string {
	switch v := a.(type) {
	case chain:
		for _, inner := range v {
			if t := CredentialType(inner, token); t != "" {
				return t
			}
		}
	case Recognizer:
		if source, ok := v.Recognize(token); ok {
			return source
		}
	}
	return ""
}

type chain []Authenticator

// Any error other than ErrInvalidToken stops the chain.
func Chain(auths ...Authenticator) Authenticator {
	return chain(auths)
}

func (c chain) Authenticate(ctx context.Context, token string) (Principal, error) {
	for _, a := range c {
		p, err := a.Authenticate(ctx, token)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, ErrInvalidToken) {
			return Principal{}, err
		}
	}
	return Principal{}, ErrInvalidToken
}

type ctxKey struct{}

func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}
