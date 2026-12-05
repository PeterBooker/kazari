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

// ScopeShare covers who can open an artifact: its visibility and its share
// links. ScopeReview covers the comments on an artifact: reading them,
// replying and resolving. ScopeWrite covers every other change short of
// deleting.
const (
	ScopeRead   = "artifacts:read"
	ScopeWrite  = "artifacts:write"
	ScopeShare  = "artifacts:share"
	ScopeReview = "artifacts:review"
	ScopeDelete = "artifacts:delete"
	ScopeAdmin  = "admin"
)

// AllScopes is every scope, in display order.
var AllScopes = []string{ScopeRead, ScopeWrite, ScopeShare, ScopeReview, ScopeDelete, ScopeAdmin}

var MemberScopes = []string{ScopeRead, ScopeWrite, ScopeShare, ScopeReview, ScopeDelete}

const (
	SourceAPIKey     = "api_key"
	SourceOAuth      = "oauth"
	SourceAdminToken = "admin_token"
	// SourceLocal is a request on the admin Unix socket, whose file
	// permissions stand in for a credential.
	SourceLocal = "local"
	// SourceSession is a person at one of Kazari's own pages, signed in in
	// a browser: the dashboard or the account page.
	SourceSession = "session"
)

// ErrInvalidToken is returned by an Authenticator that does not recognise
// the credential. Chain tries the next authenticator only on this error.
var ErrInvalidToken = errcode.Shown(errcode.Unauthorized, "auth: invalid token", "invalid or expired token")

// Principal is the authenticated caller.
type Principal struct {
	Handle string
	// Admin is the admin role with a credential that carries the admin
	// scope; Role is the person's role whatever the credential carries.
	Admin      bool
	Role       string
	Scopes     []string
	Source     string // SourceAPIKey | SourceOAuth | SourceAdminToken | SourceLocal | SourceSession
	KeyID      string // key prefix or token id, for audit and rate limiting
	QuotaBytes int64  // owner quota, 0 = unlimited
	// ClientID is the OAuth client a token was issued to; it names the
	// agent software, not the person.
	ClientID string
	// Slugs are the slug patterns the credential is restricted to: an exact
	// slug, or a prefix ending in "*". Empty means every artifact the
	// person may touch.
	Slugs []string
	// KeyScopes are the scopes an API key was issued with, which Scopes
	// holds as far as its owner's role still allows; nil for any other
	// credential.
	KeyScopes []string
	// ExpiresAt is when the credential ends whatever is done with it: an
	// API key's expiry, or that of the key an OAuth grant was approved
	// with. Nil when it has none.
	ExpiresAt *time.Time
}

// HasScope reports whether p holds scope; admins hold every scope.
func (p Principal) HasScope(scope string) bool {
	return p.Admin || slices.Contains(p.Scopes, scope)
}

// Authenticator turns a bearer token into a Principal.
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (Principal, error)
}

// AuthenticatorFunc adapts a function to Authenticator.
type AuthenticatorFunc func(ctx context.Context, token string) (Principal, error)

func (f AuthenticatorFunc) Authenticate(ctx context.Context, token string) (Principal, error) {
	return f(ctx, token)
}

// Identity is what an upstream identity provider asserts about a person.
type Identity struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	// RefreshToken renews the sign-in at the provider without the person,
	// for the identity check; "" when the provider was not asked for one
	// or sent none.
	RefreshToken string
}

// ErrIdentityRefused is an identity provider declining to renew a person's
// sign-in without them: their account was deleted or disabled there, their
// sessions were revoked, or a policy wants them to sign in again. Providers
// answer all of these alike, so what follows it must be undone by a fresh
// sign-in. The error that wraps it carries the provider's own words.
var ErrIdentityRefused = errors.New("auth: the identity provider refused to renew the sign-in")

// ErrIdentityProviderDown is an identity provider that answers for nobody:
// it could not be reached, failed, or refused Kazari's own credentials.
var ErrIdentityProviderDown = errors.New("auth: the identity provider gave no answer")

// Recognizer is an Authenticator that can tell its own credentials by their
// form, so a refused token can still be counted by credential type.
type Recognizer interface {
	// Recognize returns the Source a token of this form would have.
	Recognize(token string) (source string, ok bool)
}

// CredentialType returns the Source a's authenticators would give token, or
// "" when none recognises its form.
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

// Chain returns the first Principal its authenticators yield, in order. Any
// error other than ErrInvalidToken stops the chain.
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

// ContextWithPrincipal returns ctx carrying p.
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// FromContext returns the Principal placed by the middleware.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}
