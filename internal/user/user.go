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

// Role of a user.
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
	// ErrInvalidKey is a request for a key that cannot exist: a malformed
	// slug pattern, a lifetime over the limit.
	ErrInvalidKey = errcode.Text(errcode.InvalidArgument, "user: invalid key")
	// ErrKeyTooWide is a person's key asked to issue, rotate or revoke a key
	// that holds more than it does.
	ErrKeyTooWide     = errcode.Text(errcode.Forbidden, "user: the key making the request is too narrow")
	ErrDisabled       = errcode.Text(errcode.Forbidden, "user: disabled")
	ErrNotProvisioned = errcode.Text(errcode.Forbidden, "user: identity is not allowed on this instance")
	// ErrLastAdmin is a change that would leave the instance without an
	// active admin.
	ErrLastAdmin = errcode.Shown(errcode.LastAdmin, "user: the last active admin cannot be disabled or demoted",
		"the last active admin cannot be disabled or demoted; make another person an admin first")
	// ErrSelf is a person disabling or demoting their own account.
	ErrSelf = errcode.Shown(errcode.Forbidden, "user: nobody disables or demotes their own account",
		"nobody disables or demotes their own account; ask another admin")
	// ErrTooManyKeys is a key refused because its owner holds
	// Options.MaxKeys live ones.
	ErrTooManyKeys = errcode.Text(errcode.TooManyKeys, "user: too many live keys")
	// ErrBadPassword is a refused sign-in: an unknown name, an account
	// without a password, a disabled one or a wrong password, never told
	// apart.
	ErrBadPassword = errcode.Shown(errcode.Unauthorized, "user: wrong name or password", "wrong name or password")
	// ErrWeakPassword is a new password outside the length limits.
	ErrWeakPassword = errcode.Text(errcode.InvalidArgument, "user: password not accepted")
	// ErrLinkNotFound is a link that sets no password: unknown, used,
	// replaced, revoked or expired, or its person disabled.
	ErrLinkNotFound = errcode.Shown(errcode.NotFound, "user: link not found",
		"link not found, or it was used, replaced or has expired")
	// ErrSetupDone is a first-run setup asked of an instance that has users.
	ErrSetupDone = errcode.Shown(errcode.SetupDone, "user: the instance is already set up",
		"the instance already has users; an admin invites the others")
	// ErrBusy is a password that was not checked or set because too many
	// are being hashed and none finished in time. Trying again works.
	ErrBusy = errcode.Shown(errcode.Busy, "user: too many passwords are being checked; try again in a moment",
		"too many passwords are being checked at once; try again in a few seconds")
	// ErrHasPassword is an invite asked for a person who has set a
	// password: what they need is a reset link.
	ErrHasPassword = errcode.Shown(errcode.InvalidArgument, "user: the person already has a password",
		"the person already has a password, so an invite link is not for them; make a reset link instead")
	// ErrLocalOff is a password or a link asked of an instance whose people
	// sign in elsewhere (Options.LocalAccounts is off).
	ErrLocalOff = errcode.Shown(errcode.Forbidden, "user: built-in accounts are off on this instance",
		"built-in accounts are off on this instance; people sign in at the identity provider")
	// ErrBadRecoveryCode is a refused recovery: an unknown name, a disabled
	// account, or a code that is wrong or used, never told apart.
	ErrBadRecoveryCode = errors.New("user: wrong name or recovery code")
	// ErrPasskeyNotFound is a passkey that is unknown, another person's, or
	// whose person is disabled.
	ErrPasskeyNotFound = errors.New("user: passkey not found")
	// ErrPasskeyExists is a passkey added twice.
	ErrPasskeyExists = errors.New("user: passkey already added")
	// ErrTooManyPasskeys is a passkey refused because its person holds
	// MaxPasskeys.
	ErrTooManyPasskeys = errors.New("user: too many passkeys")
	// ErrPasskeyStale is a passkey made for a user handle the person no
	// longer has: two pages added their first passkey at once.
	ErrPasskeyStale = errors.New("user: passkey made for another user handle")
)

// Purpose is what a Link is for.
type Purpose string

const (
	PurposeInvite Purpose = "invite" // a new person sets their first password
	PurposeReset  Purpose = "reset"  // a person sets a new password
	PurposeSetup  Purpose = "setup"  // the first admin of a fresh instance is created
)

// Link is a single-use link that sets a password. Its token is shown once,
// when the link is made; only Hash (hex SHA-256 of the token) is stored.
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

// Live reports whether the link can still be used at now.
func (l *Link) Live(now time.Time) bool {
	return l.UsedAt == nil && l.RevokedAt == nil && now.Before(l.ExpiresAt)
}

// Account is how a person signs in and when they last did.
type Account struct {
	Handle      string
	HasPassword bool
	// Invited is a person who was sent an invite and has not set a password.
	Invited    bool
	Identities int
	LiveKeys   int
	// RecoveryCodes is how many unused recovery codes the person holds.
	RecoveryCodes   int
	Passkeys        int
	PasswordLoginAt *time.Time
	PasskeyLoginAt  *time.Time
	IdentityLoginAt *time.Time
	KeyUsedAt       *time.Time
}

// LastActive is the latest of the last password or passkey sign-in,
// sign-in at the identity provider and key use; nil when there is none.
func (a Account) LastActive() *time.Time {
	var last *time.Time
	for _, t := range []*time.Time{a.PasswordLoginAt, a.PasskeyLoginAt, a.IdentityLoginAt, a.KeyUsedAt} {
		if t != nil && (last == nil || t.After(*last)) {
			last = t
		}
	}
	return last
}

// MaxDisplayName is the most characters a display name keeps.
const MaxDisplayName = 200

// CleanDisplayName returns name as one line: runs of white space become one
// space, control and format characters are dropped, and it is cut to
// MaxDisplayName characters. Every display name is stored this way.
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

// User is a member or admin of the instance.
type User struct {
	ID          int64
	Handle      string
	Email       string // "" when unknown
	DisplayName string
	Role        Role
	QuotaBytes  int64 // 0 = unlimited
	DisabledAt  *time.Time
	CreatedAt   time.Time
	// IdentityRefusedAt is when the identity check last found that the
	// identity provider no longer vouches for the person; nil once they
	// have signed in there again. With Options.IdentityCheckEvery, nothing
	// they hold works in between; without it, a refusal stops nothing, and
	// the Service returns its users without one.
	IdentityRefusedAt *time.Time
}

// APIKey is a bearer credential. The secret is shown once at issue time;
// only Hash (hex SHA-256 of the whole key string) is stored.
type APIKey struct {
	ID         int64
	UserHandle string
	Prefix     string
	Hash       string
	Label      string
	Scopes     []string
	// Slugs restricts the key to artifacts whose slug matches one of these
	// patterns (artifact.MatchSlug); empty is no restriction. Set at issue
	// and never changed.
	Slugs []string
	// IssuedBy is the prefix of the key its owner issued it with; "" when an
	// admin issued it. Revoking that key revokes this one.
	IssuedBy   string
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
	RevokedAt  *time.Time
	CreatedAt  time.Time
}

// KeyStatus is the state of an API key at one moment, for credentials
// derived from the key (an OAuth grant approved with it).
type KeyStatus struct {
	Handle    string
	Active    bool       // neither revoked nor expired, and the owner neither disabled nor refused by the identity provider
	ExpiresAt *time.Time // nil when the key never expires
	Slugs     []string   // the key's restriction, empty when it has none
	Scopes    []string   // what the key acts with now: its scopes, capped at its owner's role
}

// Passkey is a WebAuthn credential a person signs in with. Record is the
// credential as the passkey package keeps it, opaque here.
type Passkey struct {
	ID           int64
	UserHandle   string
	Name         string
	CredentialID []byte
	Record       []byte
	CreatedAt    time.Time
	LastUsedAt   *time.Time
}

// Identity links an upstream (issuer, subject) pair to a user.
type Identity struct {
	Issuer       string
	Subject      string
	EmailAtLogin string
	LastLoginAt  time.Time
	// RefreshToken is the provider's refresh token from the latest
	// sign-in, sealed by a TokenSealer, which the identity check redeems;
	// "" when the provider sent none. It is written, and read only by
	// ListIdentityTokens.
	RefreshToken string
}

// IdentityToken is an identity the identity check looks at, the user it
// links to and its sealed refresh token, "" when it holds none.
type IdentityToken struct {
	Handle, Issuer, Subject, RefreshToken string
}

// Store is the persistence contract. Handles are the external key.
type Store interface {
	// CreateUser inserts u and sets u.ID. ErrHandleTaken, ErrEmailTaken.
	CreateUser(ctx context.Context, u *User) error
	// CreateInvited is CreateUser and CreateLink for u's invite l in one
	// transaction: an invited person never exists without their link.
	CreateInvited(ctx context.Context, u *User, l *Link) error
	GetUser(ctx context.Context, handle string) (*User, error)
	// GetUserByEmail matches case-insensitively. ErrNotFound.
	GetUserByEmail(ctx context.Context, email string) (*User, error)
	// ListUsers returns every user ordered by handle.
	ListUsers(ctx context.Context) ([]User, error)
	// UpdateUser calls fn on the user's current row and, when it returns
	// nil, writes the email, display name, role, quota and disabled_at fn
	// left, in one transaction, so fields fn leaves alone keep concurrent
	// changes. It returns the user as written. An error from fn writes
	// nothing and is returned as is. ErrNotFound. ErrLastAdmin, with
	// nothing written, when the user was an active admin, no longer is and
	// no other active admin exists.
	UpdateUser(ctx context.Context, handle string, fn func(u *User) error) (*User, error)

	// CreateKey inserts k and sets k.ID. Everything it depends on is read
	// in its transaction, as of k.CreatedAt: ErrDisabled for a disabled
	// user; ErrKeyNotFound when k.IssuedBy names no live key of the same
	// user, so a key revoked a moment ago issues nothing; ErrTooManyKeys
	// when maxLive > 0 and the user already holds that many keys that are
	// neither revoked nor expired. Nothing is written on an error.
	CreateKey(ctx context.Context, k *APIKey, maxLive int) error
	// RotateKey is CreateKey for the successor of the user's live key with
	// prefix, which in the same transaction is set to expire at expires
	// unless it ends sooner. The key being replaced does not count against
	// maxLive: a rotation adds no key once its overlap has passed.
	// ErrKeyNotFound when the key is unknown, revoked or expired.
	RotateKey(ctx context.Context, prefix string, k *APIKey, expires time.Time, maxLive int) error
	// GetKey returns the key and its user by prefix, including revoked and
	// expired keys; the caller decides. ErrKeyNotFound.
	GetKey(ctx context.Context, prefix string) (*APIKey, *User, error)
	// ListKeys returns a user's keys, newest first. ErrNotFound.
	ListKeys(ctx context.Context, handle string) ([]APIKey, error)
	// RevokeKey sets revoked_at on one key and on every key issued with it,
	// directly or through another, unless already set. It returns the
	// prefixes of the issued keys it revoked. ErrKeyNotFound.
	RevokeKey(ctx context.Context, handle, prefix string, at time.Time) (issued []string, err error)
	// RevokeAllKeys revokes every live key of a user. ErrNotFound.
	RevokeAllKeys(ctx context.Context, handle string, at time.Time) error
	TouchKey(ctx context.Context, prefix string, at time.Time) error

	// GetIdentity returns the user linked to (issuer, subject). ErrNotFound.
	GetIdentity(ctx context.Context, issuer, subject string) (*User, error)
	// LinkIdentity upserts the link, moving it from any other user and
	// setting email_at_login and last_login_at. A zero LastLoginAt is a
	// link made by hand, which nobody has signed in with and which keeps
	// the refresh token the link holds. Any other is a sign-in: the link
	// then holds that sign-in's refresh token, none when id has none, and
	// the user's IdentityRefusedAt is cleared in the same transaction.
	// ErrNotFound.
	LinkIdentity(ctx context.Context, handle string, id Identity) error
	UnlinkIdentity(ctx context.Context, handle, issuer, subject string) error
	// ListIdentities leaves the refresh tokens out.
	ListIdentities(ctx context.Context, handle string) ([]Identity, error)
	// ListIdentityTokens returns what the identity check has to look at
	// among the identities of issuer whose user is neither disabled nor
	// refused already: those that hold a refresh token nobody has signed in
	// with or renewed since due, and those that hold none though someone
	// has signed in with them. Ordered by handle and subject.
	ListIdentityTokens(ctx context.Context, issuer string, due time.Time) ([]IdentityToken, error)
	// RenewIdentityToken records that the provider renewed the identity's
	// refresh token at the given time and stores next in its place, if the
	// identity still holds token, and reports whether it did: a sign-in in
	// the meantime stored its own, which stays.
	RenewIdentityToken(ctx context.Context, issuer, subject, token, next string, at time.Time) (bool, error)
	// RefuseIdentity drops the identity's refresh token and stamps its
	// user's IdentityRefusedAt with at, in one transaction, if the identity
	// still holds token, and reports whether it did: a person who signed in
	// in the meantime is not refused.
	RefuseIdentity(ctx context.Context, issuer, subject, token string, at time.Time) (bool, error)
	// CountUsers counts users by role and whether they are disabled.
	CountUsers(ctx context.Context) ([]Count, error)

	// PasswordHash returns the user's password hash, or "" when the user
	// has no password or does not exist.
	PasswordHash(ctx context.Context, handle string) (string, error)
	// SetPassword stores hash as the user's password. ErrNotFound.
	SetPassword(ctx context.Context, handle, hash string, at time.Time) error
	// TouchPassword records a sign-in with the password. A user without a
	// password is not an error.
	TouchPassword(ctx context.Context, handle string, at time.Time) error

	// CreateLink inserts l, sets l.ID and revokes, at l.CreatedAt, every
	// earlier link of the same person and purpose that is still unused, so
	// one link per person and purpose works at a time. ErrNotFound for an
	// unknown handle. A PurposeSetup link names no user and is refused with
	// ErrSetupDone once any user exists.
	CreateLink(ctx context.Context, l *Link) error
	// GetLink returns the link whose token hashes to hash, in any state,
	// with its user (nil for PurposeSetup). ErrLinkNotFound.
	GetLink(ctx context.Context, hash string) (*Link, *User, error)
	// ListLinks returns the links that can be used at now, newest first:
	// unused, unrevoked and unexpired, their person enabled, and a setup
	// link only while no user exists.
	ListLinks(ctx context.Context, now time.Time) ([]Link, error)
	// RevokeUserLinks revokes every unused link of the user. ErrNotFound.
	RevokeUserLinks(ctx context.Context, handle string, at time.Time) error
	// RevokeLink revokes the link with id if it is live at the given time,
	// and returns it. ErrLinkNotFound otherwise.
	RevokeLink(ctx context.Context, id int64, at time.Time) (*Link, error)
	// UseLink marks the link used at the given time, stores passwordHash
	// for its user and revokes that user's other unused links, in one
	// transaction, and returns the link and the user: a link that was
	// passed over must not set the password again later.
	// ErrLinkNotFound unless the link is live then and its user enabled.
	// For a PurposeSetup link it first inserts first as a new user, and
	// answers ErrSetupDone, with nothing written, if any user exists: of
	// two people racing for a fresh instance one becomes its admin.
	// ErrHandleTaken and ErrEmailTaken cannot occur on an empty table.
	UseLink(ctx context.Context, hash string, at time.Time, passwordHash string, first *User) (*Link, *User, error)

	// ReplaceRecoveryCodes deletes the user's recovery codes and stores
	// hashes as the new set. ErrNotFound.
	ReplaceRecoveryCodes(ctx context.Context, handle string, hashes []string, at time.Time) error
	// HasRecoveryCode reports whether the user holds an unused code with
	// hash. An unknown user holds none.
	HasRecoveryCode(ctx context.Context, handle, hash string) (bool, error)
	// UseRecoveryCode marks the user's unused code with hash used, stores
	// passwordHash and revokes the user's unused links, in one transaction,
	// and returns how many unused codes are left. ErrBadRecoveryCode, with
	// nothing written, for an unknown or disabled user or a code that is
	// not theirs or is used.
	UseRecoveryCode(ctx context.Context, handle, hash string, at time.Time, passwordHash string) (left int, err error)
	// DeleteRecoveryCodes deletes every recovery code of the user.
	DeleteRecoveryCodes(ctx context.Context, handle string) error

	// PasskeyUserID returns the user handle the user's passkeys are made
	// for, or nil when they have never added one. ErrNotFound.
	PasskeyUserID(ctx context.Context, handle string) ([]byte, error)
	// CreatePasskey inserts p for p.UserHandle and sets p.ID, storing
	// webauthnID as the user's passkey user handle if they have none, in one
	// transaction. ErrNotFound, ErrDisabled; ErrPasskeyStale when the user
	// has another user handle; ErrTooManyPasskeys when they hold max;
	// ErrPasskeyExists for a credential id that is stored already.
	CreatePasskey(ctx context.Context, p *Passkey, webauthnID []byte, max int) error
	// ListPasskeys returns the user's passkeys, oldest first. ErrNotFound.
	ListPasskeys(ctx context.Context, handle string) ([]Passkey, error)
	// GetPasskey returns the passkey with credentialID, its user and the
	// user's passkey user handle. ErrPasskeyNotFound.
	GetPasskey(ctx context.Context, credentialID []byte) (*Passkey, *User, []byte, error)
	// TouchPasskey stores the record a sign-in updated and when it was.
	TouchPasskey(ctx context.Context, id int64, record []byte, at time.Time) error
	// DeletePasskey deletes the user's passkey id and returns it.
	// ErrPasskeyNotFound.
	DeletePasskey(ctx context.Context, handle string, id int64) (*Passkey, error)
	// DeletePasskeys deletes every passkey of the user.
	DeletePasskeys(ctx context.Context, handle string) error

	// ListAccounts returns every user's Account, ordered by handle, with
	// keys counted as live at now.
	ListAccounts(ctx context.Context, now time.Time) ([]Account, error)
	// GetAccount is ListAccounts for one user. ErrNotFound.
	GetAccount(ctx context.Context, handle string, now time.Time) (Account, error)
}

// Count is how many users have a role and disabled state.
type Count struct {
	Role     Role
	Disabled bool
	Count    int64
}
