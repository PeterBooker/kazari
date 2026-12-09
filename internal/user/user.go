// Package user manages users, API keys and identity provisioning. Service
// implements auth.Authenticator.
package user

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/errcode"
)

type Role string

const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// KeyPrefix starts every API key: kzk_<8-char prefix>_<secret>.
const KeyPrefix = "kzk_"

var (
	ErrNotFound      = errcode.Shown(errcode.NotFound, "user: not found", "user not found")
	ErrKeyNotFound   = errcode.Shown(errcode.NotFound, "user: key not found", "key not found")
	ErrHandleTaken   = errcode.Text(errcode.HandleTaken, "user: handle is taken")
	ErrEmailTaken    = errcode.Text(errcode.EmailTaken, "user: email is taken")
	ErrInvalidHandle = errcode.Text(errcode.InvalidArgument, "user: invalid handle")
	ErrInvalidRole   = errcode.Text(errcode.InvalidArgument, "user: invalid role")
	ErrInvalidScope  = errcode.Text(errcode.InvalidArgument, "user: invalid scope")
	// ErrInvalidKey is a key that cannot exist, such as a malformed slug pattern or a lifetime over the limit.
	ErrInvalidKey = errcode.Text(errcode.InvalidArgument, "user: invalid key")
	// ErrKeyTooWide is a person's key asked to issue, rotate or revoke a key that holds more than it does.
	ErrKeyTooWide     = errcode.Text(errcode.Forbidden, "user: the key making the request is too narrow")
	ErrDisabled       = errcode.Text(errcode.Forbidden, "user: disabled")
	ErrNotProvisioned = errcode.Text(errcode.Forbidden, "user: identity is not allowed on this instance")
	ErrLastAdmin      = errcode.Shown(errcode.LastAdmin, "user: the last active admin cannot be disabled or demoted",
		"the last active admin cannot be disabled or demoted; make another person an admin first")
	ErrSelf = errcode.Shown(errcode.Forbidden, "user: nobody disables or demotes their own account",
		"nobody disables or demotes their own account; ask another admin")
	ErrTooManyKeys = errcode.Text(errcode.TooManyKeys, "user: too many live keys")
	// ErrKeyRotated is a rotation asked of a key a rotation replaced already, which is still in its overlap.
	ErrKeyRotated = errcode.Shown(errcode.KeyRotated, "user: key is rotated already",
		"the key was rotated already and works only until its overlap ends; rotate the key that replaced it, which has its label and was created at its rotated_at")
	// ErrBadPassword never tells apart an unknown name, an account without a password, a disabled one or a wrong password.
	ErrBadPassword  = errcode.Shown(errcode.Unauthorized, "user: wrong name or password", "wrong name or password")
	ErrWeakPassword = errcode.Text(errcode.InvalidArgument, "user: password not accepted")
	// ErrLinkNotFound is a link that is unknown, used, replaced, revoked or expired, or whose person is disabled.
	ErrLinkNotFound = errcode.Shown(errcode.NotFound, "user: link not found",
		"link not found, or it was used, replaced or has expired")
	ErrSetupDone = errcode.Shown(errcode.SetupDone, "user: the instance is already set up",
		"the instance already has users; an admin invites the others")
	// ErrBusy is too many passwords being hashed with none finished in time. Trying again works.
	ErrBusy = errcode.Shown(errcode.Busy, "user: too many passwords are being checked; try again in a moment",
		"too many passwords are being checked at once; try again in a few seconds")
	// ErrHasPassword is an invite asked for a person with a password; they need a reset link.
	ErrHasPassword = errcode.Shown(errcode.InvalidArgument, "user: the person already has a password",
		"the person already has a password, so an invite link is not for them; make a reset link instead")
	ErrLocalOff = errcode.Shown(errcode.Forbidden, "user: built-in accounts are off on this instance",
		"built-in accounts are off on this instance; people sign in at the identity provider")
	// ErrBadRecoveryCode never tells apart an unknown name, a disabled account, or a wrong or used code.
	ErrBadRecoveryCode = errors.New("user: wrong name or recovery code")
	// ErrPasskeyNotFound is a passkey that is unknown, another person's, or whose person is disabled.
	ErrPasskeyNotFound = errors.New("user: passkey not found")
	ErrPasskeyExists   = errors.New("user: passkey already added")
	ErrTooManyPasskeys = errors.New("user: too many passkeys")
	// ErrPasskeyStale is a passkey made for a user handle the person no longer has: two pages added their first passkey at once.
	ErrPasskeyStale = errors.New("user: passkey made for another user handle")
)

type Purpose string

const (
	PurposeInvite Purpose = "invite" // a new person sets their first password
	PurposeReset  Purpose = "reset"  // a person sets a new password
	PurposeSetup  Purpose = "setup"  // the first admin of a fresh instance is created
)

// The token is shown once; only Hash (hex SHA-256) is stored.
type Link struct {
	ID         int64
	UserHandle string // "" for PurposeSetup
	Purpose    Purpose
	Hash       string
	// RevokeAll makes using a reset link revoke the person's keys and OAuth
	// grants too.
	RevokeAll bool
	CreatedBy string
	CreatedAt time.Time
	ExpiresAt time.Time
	UsedAt    *time.Time
	RevokedAt *time.Time
}

func (l *Link) Live(now time.Time) bool {
	return l.UsedAt == nil && l.RevokedAt == nil && now.Before(l.ExpiresAt)
}

type Account struct {
	Handle          string
	HasPassword     bool
	Invited         bool
	Identities      int
	LiveKeys        int
	RecoveryCodes   int
	Passkeys        int
	PasswordLoginAt *time.Time
	PasskeyLoginAt  *time.Time
	IdentityLoginAt *time.Time
	KeyUsedAt       *time.Time
}

func (a Account) LastActive() *time.Time {
	var last *time.Time
	for _, t := range []*time.Time{a.PasswordLoginAt, a.PasskeyLoginAt, a.IdentityLoginAt, a.KeyUsedAt} {
		if t != nil && (last == nil || t.After(*last)) {
			last = t
		}
	}
	return last
}

const MaxDisplayName = 200

// Collapses white space runs, drops control and format characters and cuts to MaxDisplayName characters. Every display name is stored this way.
func CleanDisplayName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		// Joiners are kept: some scripts and emoji need them to read right.
		case r == '\u200c' || r == '\u200d':
			return r
		case r == utf8.RuneError, unicode.Is(unicode.Cc, r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > MaxDisplayName {
		name = strings.TrimRight(string([]rune(name)[:MaxDisplayName]), " ")
	}
	return name
}

type User struct {
	ID          int64
	Handle      string
	Email       string // "" when unknown
	DisplayName string
	Role        Role
	QuotaBytes  int64 // 0 = unlimited
	DisabledAt  *time.Time
	CreatedAt   time.Time
	// IdentityRefusedAt is when the identity check found the provider no longer vouches for the person; nil once they sign in there again. With Options.IdentityCheckEvery nothing they hold works meanwhile; without it a refusal stops nothing and the Service returns users without it.
	IdentityRefusedAt *time.Time
}

// The secret is shown once at issue; only Hash (hex SHA-256 of the whole key string) is stored.
type APIKey struct {
	ID         int64
	UserHandle string
	Prefix     string
	Hash       string
	Label      string
	Scopes     []string
	// Slugs are artifact.MatchSlug patterns; empty is no restriction. Never changed after issue.
	Slugs []string
	// IssuedBy is the prefix of the key its owner issued it with; "" for an admin. Revoking that key revokes this one.
	IssuedBy   string
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
	RevokedAt  *time.Time
	// RotatedAt is when a rotation replaced the key, the instant its successor was created. The key works until ExpiresAt and is not rotated again. Read where keys are listed, not where a credential is checked: no request needs it.
	RotatedAt *time.Time
	CreatedAt time.Time
}

type KeyStatus struct {
	Handle    string
	Active    bool       // neither revoked nor expired, and the owner neither disabled nor refused by the identity provider
	ExpiresAt *time.Time // nil when the key never expires
	Slugs     []string   // the key's restriction, empty when it has none
	Scopes    []string   // what the key acts with now: its scopes, capped at its owner's role
}

// Record is opaque here: the passkey package's credential.
type Passkey struct {
	ID           int64
	UserHandle   string
	Name         string
	CredentialID []byte
	Record       []byte
	CreatedAt    time.Time
	LastUsedAt   *time.Time
}

type Identity struct {
	Issuer       string
	Subject      string
	EmailAtLogin string
	LastLoginAt  time.Time
	// RefreshToken is the latest sign-in's, sealed by a TokenSealer; "" when none was sent. Read only by ListIdentityTokens.
	RefreshToken string
}

type IdentityToken struct {
	Handle, Issuer, Subject, RefreshToken string
}

type Count struct {
	Role     Role
	Disabled bool
	Count    int64
}
