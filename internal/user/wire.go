package user

import (
	"net/url"
	"time"

	"github.com/PeterBooker/kazari/internal/auth"
)

// Me is GET /me. Slugs is the credential's restriction: the slug patterns it
// may see and change, absent when it has none. ExpiresAt is when the
// credential ends whatever is done with it: an API key's expiry, or that of
// the key an OAuth connection was approved with.
type Me struct {
	Handle     string     `json:"handle"`
	Admin      bool       `json:"admin"`
	Role       string     `json:"role,omitempty"`
	Scopes     []string   `json:"scopes"`
	Source     string     `json:"source"`
	Slugs      []string   `json:"slugs,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	QuotaBytes int64      `json:"quota_bytes"`
	UsedBytes  int64      `json:"used_bytes"`
}

// PageView is a page of GET /users, by handle. NextCursor continues the list as the
// cursor of the next request, and is absent on the last page.
type PageView struct {
	Users      []View `json:"users"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// View is a user as the admin API returns it.
type View struct {
	Handle      string     `json:"handle"`
	Email       string     `json:"email,omitempty"`
	DisplayName string     `json:"display_name,omitempty"`
	Role        string     `json:"role"`
	QuotaBytes  int64      `json:"quota_bytes"`
	UsedBytes   int64      `json:"used_bytes,omitempty"`
	DisabledAt  *time.Time `json:"disabled_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	// IdentityRefusedAt is when the identity check found that the identity
	// provider no longer vouches for the person, absent once they have
	// signed in there again, and while the check is off.
	IdentityRefusedAt *time.Time     `json:"identity_refused_at,omitempty"`
	Identities        []IdentityView `json:"identities,omitempty"`
	// How the person signs in, on the admin API: whether they have set a
	// password, whether an invite is waiting for them to, their unused
	// recovery codes, their passkeys, their live keys and the latest of their sign-ins and
	// key uses.
	Password      bool       `json:"password,omitempty"`
	Invited       bool       `json:"invited,omitempty"`
	RecoveryCodes int        `json:"recovery_codes,omitempty"`
	Passkeys      int        `json:"passkeys,omitempty"`
	Keys          int        `json:"keys,omitempty"`
	LastActiveAt  *time.Time `json:"last_active_at,omitempty"`
	Sessions      *int       `json:"sessions,omitempty"`
}

type IdentityView struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	Email   string `json:"email,omitempty"`
	// LastLoginAt is absent for an identity an admin linked that has not
	// signed in yet.
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
}

type CreateBody struct {
	Handle      string `json:"handle"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Role        string `json:"role,omitempty"` // member (default) | admin
	QuotaBytes  *int64 `json:"quota_bytes,omitempty"`
}

// InviteBody is POST /invites on the admin API: a new user, and the
// link that lets them set a password.
type InviteBody struct {
	Handle      string `json:"handle"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Role        string `json:"role,omitempty"` // member (default) | admin
	QuotaBytes  *int64 `json:"quota_bytes,omitempty"`
}

// LinkBody is POST /users/{handle}/links: a new invite or reset link for
// an existing user, ending the one before it.
type LinkBody struct {
	Purpose string `json:"purpose"` // invite | reset
	// RevokeAll makes using a reset link also revoke the user's API keys and
	// OAuth grants.
	RevokeAll bool `json:"revoke_all,omitempty"`
}

// LinkView is a single-use link that sets a password. User is empty for the
// setup link, which creates the first admin.
type LinkView struct {
	ID        int64     `json:"id"`
	User      string    `json:"user,omitempty"`
	Purpose   string    `json:"purpose"` // invite | reset | setup
	RevokeAll bool      `json:"revoke_all,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// CreatedLink is a new link with its address, which holds the token and is
// never available again.
type CreatedLink struct {
	LinkView
	URL string `json:"url"`
}

type Invited struct {
	User View        `json:"user"`
	Link CreatedLink `json:"link"`
}

type UpdateBody struct {
	Email       *string `json:"email,omitempty"`
	DisplayName *string `json:"display_name,omitempty"`
	Role        *string `json:"role,omitempty"`
	QuotaBytes  *int64  `json:"quota_bytes,omitempty"`
	Disabled    *bool   `json:"disabled,omitempty"`
}

type IdentityBody struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	Email   string `json:"email,omitempty"`
}

// APIKeyView is a key as listed (never the secret). Slugs is its restriction,
// absent when it has none; IssuedBy the prefix of the key it was issued
// with, absent when an admin issued it.
type APIKeyView struct {
	Prefix     string     `json:"prefix"`
	Label      string     `json:"label,omitempty"`
	Scopes     []string   `json:"scopes"`
	Slugs      []string   `json:"slugs,omitempty"`
	IssuedBy   string     `json:"issued_by,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	RotatedAt  *time.Time `json:"rotated_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// IssueKeyBody is POST /users/{handle}/keys and POST /me/keys. Slugs are
// slug patterns, an exact slug or a prefix ending in "*"; ExpiresIn is a
// duration such as 720h or 90d.
type IssueKeyBody struct {
	Label     string   `json:"label,omitempty"`
	Scopes    []string `json:"scopes,omitempty"` // default: read, write, share, delete
	Slugs     []string `json:"slugs,omitempty"`
	ExpiresIn string   `json:"expires_in,omitempty"`
}

// IssuedKey carries the secret exactly once. Replaces is set by a rotation:
// the key the new one replaces, with the expiry the rotation gave it.
type IssuedKey struct {
	Key      string      `json:"key"`
	APIKey   APIKeyView  `json:"api_key"`
	Replaces *APIKeyView `json:"replaces,omitempty"`
}

// RotateKeyBody is the optional body of the two rotate routes. Overlap is
// how long the old key keeps working, such as 24h (the default), 7d (the
// most) or 0.
type RotateKeyBody struct {
	Overlap string `json:"overlap,omitempty"`
}

// MeOf is GET /me for the principal p, who stores used bytes.
func MeOf(p auth.Principal, used int64) Me {
	scopes := p.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return Me{Handle: p.Handle, Admin: p.Admin, Role: p.Role, Scopes: scopes, Source: p.Source, Slugs: p.Slugs, ExpiresAt: p.ExpiresAt,
		QuotaBytes: p.QuotaBytes, UsedBytes: used}
}

// View leaves out how the person signs in, which WithAccount adds.
func (u *User) View() View {
	return View{
		Handle:      u.Handle,
		Email:       u.Email,
		DisplayName: u.DisplayName,
		Role:        string(u.Role),
		QuotaBytes:  u.QuotaBytes,
		DisabledAt:  u.DisabledAt,
		CreatedAt:   u.CreatedAt,

		IdentityRefusedAt: u.IdentityRefusedAt,
	}
}

func (v View) WithAccount(a Account) View {
	v.Password, v.Invited, v.Keys, v.LastActiveAt = a.HasPassword, a.Invited, a.LiveKeys, a.LastActive()
	v.RecoveryCodes, v.Passkeys = a.RecoveryCodes, a.Passkeys
	return v
}

func (id Identity) View() IdentityView {
	out := IdentityView{Issuer: id.Issuer, Subject: id.Subject, Email: id.EmailAtLogin}
	if !id.LastLoginAt.IsZero() {
		out.LastLoginAt = &id.LastLoginAt
	}
	return out
}

func (l *Link) View() LinkView {
	return LinkView{
		ID:        l.ID,
		User:      l.UserHandle,
		Purpose:   string(l.Purpose),
		RevokeAll: l.RevokeAll,
		CreatedBy: l.CreatedBy,
		CreatedAt: l.CreatedAt,
		ExpiresAt: l.ExpiresAt,
	}
}

// Created is the link with its address under root, the instance's apex URL.
func (l *Link) Created(root, token string) CreatedLink {
	return CreatedLink{LinkView: l.View(), URL: AccountLinkURL(root, l.Purpose, token)}
}

// AccountLinkURL puts the token in the query string, which the access log and spans leave out, never in the path.
func AccountLinkURL(root string, purpose Purpose, token string) string {
	return root + "account/" + string(purpose) + "?token=" + url.QueryEscape(token)
}

func (k *APIKey) View() APIKeyView {
	scopes := k.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return APIKeyView{
		Prefix:     k.Prefix,
		Label:      k.Label,
		Scopes:     scopes,
		Slugs:      k.Slugs,
		IssuedBy:   k.IssuedBy,
		LastUsedAt: k.LastUsedAt,
		ExpiresAt:  k.ExpiresAt,
		RevokedAt:  k.RevokedAt,
		RotatedAt:  k.RotatedAt,
		CreatedAt:  k.CreatedAt,
	}
}
