// Package user manages users, API keys and identity provisioning. Service
// implements auth.Authenticator.
package user

import (
	"context"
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
	CreatedAt  time.Time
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

type Store interface {
	// Sets u.ID. ErrHandleTaken, ErrEmailTaken.
	CreateUser(ctx context.Context, u *User) error
	// CreateInvited is CreateUser and CreateLink in one transaction: an invited person never exists without their link.
	CreateInvited(ctx context.Context, u *User, l *Link) error
	GetUser(ctx context.Context, handle string) (*User, error)
	// GetUserByEmail matches case-insensitively. ErrNotFound.
	GetUserByEmail(ctx context.Context, email string) (*User, error)
	ListUsers(ctx context.Context) ([]User, error)
	// UpdateUser calls fn on the current row and writes the email, display name, role, quota and disabled_at fn left, in one transaction, so fields it leaves alone keep concurrent changes. An error from fn writes nothing and is returned as is. ErrNotFound. ErrLastAdmin, with nothing written, when the user was an active admin, no longer is and no other active admin exists.
	UpdateUser(ctx context.Context, handle string, fn func(u *User) error) (*User, error)

	// CreateKey reads everything it depends on in its transaction, as of k.CreatedAt: ErrDisabled for a disabled user; ErrKeyNotFound when k.IssuedBy names no live key of the same user, so a key revoked a moment ago issues nothing; ErrTooManyKeys when maxLive > 0 and the user holds that many keys neither revoked nor expired. Nothing is written on an error.
	CreateKey(ctx context.Context, k *APIKey, maxLive int) error
	// RotateKey is CreateKey for the successor of the user's live key, which in the same transaction expires at expires unless it ends sooner. The key being replaced does not count against maxLive: a rotation adds no key once its overlap has passed. ErrKeyNotFound when the key is unknown, revoked or expired.
	RotateKey(ctx context.Context, prefix string, k *APIKey, expires time.Time, maxLive int) error
	// GetKey includes revoked and expired keys; the caller decides. ErrKeyNotFound.
	GetKey(ctx context.Context, prefix string) (*APIKey, *User, error)
	// Newest first. ErrNotFound.
	ListKeys(ctx context.Context, handle string) ([]APIKey, error)
	// RevokeKey also revokes every key issued with it, directly or through another, unless already revoked, and returns those prefixes. ErrKeyNotFound.
	RevokeKey(ctx context.Context, handle, prefix string, at time.Time) (issued []string, err error)
	// ErrNotFound.
	RevokeAllKeys(ctx context.Context, handle string, at time.Time) error
	TouchKey(ctx context.Context, prefix string, at time.Time) error

	// ErrNotFound.
	GetIdentity(ctx context.Context, issuer, subject string) (*User, error)
	// LinkIdentity moves the link from any other user and sets email_at_login and last_login_at. A zero LastLoginAt is a link made by hand: nobody has signed in, and it keeps the link's refresh token. Any other is a sign-in: the link holds that sign-in's refresh token (none when id has none) and the user's IdentityRefusedAt is cleared in the same transaction. ErrNotFound.
	LinkIdentity(ctx context.Context, handle string, id Identity) error
	UnlinkIdentity(ctx context.Context, handle, issuer, subject string) error
	// ListIdentities leaves the refresh tokens out.
	ListIdentities(ctx context.Context, handle string) ([]Identity, error)
	// ListIdentityTokens returns what the identity check has to look at among the identities of issuer whose user is neither disabled nor refused: those holding a refresh token nobody has signed in with or renewed since due, and those holding none though someone has signed in. Ordered by handle and subject.
	ListIdentityTokens(ctx context.Context, issuer string, due time.Time) ([]IdentityToken, error)
	// RenewIdentityToken records the renewal at the given time and stores next in place of token, if the identity still holds token, and reports whether it did: a sign-in in the meantime stored its own, which stays.
	RenewIdentityToken(ctx context.Context, issuer, subject, token, next string, at time.Time) (bool, error)
	// RefuseIdentity drops the token and stamps the user's IdentityRefusedAt with at, in one transaction, if the identity still holds token, and reports whether it did: a person who signed in meanwhile is not refused.
	RefuseIdentity(ctx context.Context, issuer, subject, token string, at time.Time) (bool, error)
	CountUsers(ctx context.Context) ([]Count, error)

	// PasswordHash returns "" when the user has no password or does not exist.
	PasswordHash(ctx context.Context, handle string) (string, error)
	// ErrNotFound.
	SetPassword(ctx context.Context, handle, hash string, at time.Time) error
	// A user without a password is not an error.
	TouchPassword(ctx context.Context, handle string, at time.Time) error

	// CreateLink revokes, at l.CreatedAt, every earlier unused link of the same person and purpose, so one works at a time. ErrNotFound for an unknown handle. A PurposeSetup link names no user and is refused with ErrSetupDone once any user exists.
	CreateLink(ctx context.Context, l *Link) error
	// GetLink returns the link in any state, with its user (nil for PurposeSetup). ErrLinkNotFound.
	GetLink(ctx context.Context, hash string) (*Link, *User, error)
	// ListLinks returns the links usable at now, newest first: unused, unrevoked, unexpired, person enabled; a setup link only while no user exists.
	ListLinks(ctx context.Context, now time.Time) ([]Link, error)
	// ErrNotFound.
	RevokeUserLinks(ctx context.Context, handle string, at time.Time) error
	// RevokeLink returns the link if it is live at the given time. ErrLinkNotFound otherwise.
	RevokeLink(ctx context.Context, id int64, at time.Time) (*Link, error)
	// UseLink stores passwordHash for its user and revokes that user's other unused links, in one transaction: a link passed over must not set the password again later. ErrLinkNotFound unless the link is live then and its user enabled. For PurposeSetup it first inserts first as a new user and answers ErrSetupDone, with nothing written, if any user exists: of two people racing for a fresh instance one becomes its admin. ErrHandleTaken and ErrEmailTaken cannot occur on an empty table.
	UseLink(ctx context.Context, hash string, at time.Time, passwordHash string, first *User) (*Link, *User, error)

	// ErrNotFound.
	ReplaceRecoveryCodes(ctx context.Context, handle string, hashes []string, at time.Time) error
	// An unknown user holds none.
	HasRecoveryCode(ctx context.Context, handle, hash string) (bool, error)
	// UseRecoveryCode stores passwordHash and revokes the user's unused links in one transaction, and returns how many unused codes are left. ErrBadRecoveryCode, with nothing written, for an unknown or disabled user or a code that is not theirs or is used.
	UseRecoveryCode(ctx context.Context, handle, hash string, at time.Time, passwordHash string) (left int, err error)
	DeleteRecoveryCodes(ctx context.Context, handle string) error

	// nil when they never added one. ErrNotFound.
	PasskeyUserID(ctx context.Context, handle string) ([]byte, error)
	// CreatePasskey stores webauthnID as the user's passkey user handle if they have none, in one transaction. ErrNotFound, ErrDisabled; ErrPasskeyStale when the user has another user handle; ErrTooManyPasskeys when they hold max; ErrPasskeyExists for a stored credential id.
	CreatePasskey(ctx context.Context, p *Passkey, webauthnID []byte, max int) error
	// Oldest first. ErrNotFound.
	ListPasskeys(ctx context.Context, handle string) ([]Passkey, error)
	// Returns the passkey's user and their passkey user handle. ErrPasskeyNotFound.
	GetPasskey(ctx context.Context, credentialID []byte) (*Passkey, *User, []byte, error)
	TouchPasskey(ctx context.Context, id int64, record []byte, at time.Time) error
	// ErrPasskeyNotFound.
	DeletePasskey(ctx context.Context, handle string, id int64) (*Passkey, error)
	DeletePasskeys(ctx context.Context, handle string) error

	// Keys are counted as live at now.
	ListAccounts(ctx context.Context, now time.Time) ([]Account, error)
	// ErrNotFound.
	GetAccount(ctx context.Context, handle string, now time.Time) (Account, error)
}

type Count struct {
	Role     Role
	Disabled bool
	Count    int64
}
