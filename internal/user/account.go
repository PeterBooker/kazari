package user

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/instrument"
)

// Built-in accounts: a password per person, and single-use links that set one. Nothing is emailed: an admin copies a link and hands it over.

const LinkPrefix = "kzl_"

const (
	DefaultSetupTTL = time.Hour
	// DefaultMaxHashes at DefaultArgon2 holds a quarter of a 1 GiB host.
	DefaultMaxHashes = 4
)

var linkTokenLen = len(LinkPrefix) + keyEncoding.EncodedLen(secretBytes)

func newLinkToken() (string, error) {
	var b [secretBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("user: generate link: %w", err)
	}
	return LinkPrefix + keyEncoding.EncodeToString(b[:]), nil
}

// IsLinkToken lets a malformed token be refused without a query.
func IsLinkToken(token string) bool {
	rest, ok := strings.CutPrefix(token, LinkPrefix)
	return ok && len(token) == linkTokenLen && isBase32(rest)
}

type InviteRequest struct {
	Handle      string
	Email       string
	DisplayName string
	Role        Role   // "" = RoleMember
	QuotaBytes  *int64 // nil = Options.DefaultQuota
}

// The token is never available again. Only an admin invites an admin. The errors of CreateUser, and ErrLocalOff.
func (s *Service) Invite(ctx context.Context, req InviteRequest) (_ *User, _ *Link, token string, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "user.invite")
	defer func() { endSpan(span, err) }()
	if !s.opts.LocalAccounts {
		return nil, nil, "", ErrLocalOff
	}
	// Checked here, not per route: every route that invites passes through.
	if req.Role == RoleAdmin {
		if p, ok := auth.FromContext(ctx); !ok || !p.Admin {
			return nil, nil, "", fmt.Errorf("%w: only an admin invites an admin", ErrInvalidRole)
		}
	}
	u, err := s.newUser(CreateUserRequest(req))
	if err != nil {
		return nil, nil, "", err
	}
	l, token, err := s.buildLink(ctx, u.Handle, PurposeInvite, false)
	if err != nil {
		return nil, nil, "", err
	}
	if err := s.store.CreateInvited(ctx, u, l); err != nil {
		return nil, nil, "", err
	}
	s.recordCreated(ctx, u)
	s.linkCreated(ctx, l)
	return u, l, token, nil
}

// IssueLink ends any earlier link of the same purpose: PurposeInvite replaces a lost or lapsed invite, PurposeReset is for a person with a password or who lost it. With revokeAll, using a reset also revokes keys, recovery codes, passkeys and OAuth grants. ErrNotFound, ErrDisabled, ErrLocalOff.
func (s *Service) IssueLink(ctx context.Context, handle string, purpose Purpose, revokeAll bool) (_ *Link, token string, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "user.issue_link")
	defer func() { endSpan(span, err) }()
	if purpose != PurposeInvite && purpose != PurposeReset {
		return nil, "", fmt.Errorf("user: issue link: unknown purpose %q", purpose)
	}
	u, err := s.store.GetUser(ctx, handle)
	if err != nil {
		return nil, "", err
	}
	if u.DisabledAt != nil {
		return nil, "", fmt.Errorf("user: issue link for %q: %w", handle, ErrDisabled)
	}
	if purpose == PurposeInvite {
		// An invite ends no session; for a person who has signed in, a new
		// password has to, which is what a reset does.
		hash, err := s.store.PasswordHash(ctx, handle)
		if err != nil {
			return nil, "", err
		}
		if hash != "" {
			return nil, "", fmt.Errorf("user: invite %q: %w; make a reset link instead", handle, ErrHasPassword)
		}
	}
	return s.newLink(ctx, handle, purpose, revokeAll && purpose == PurposeReset)
}

// SetupLink creates the first admin of a fresh instance, ending any earlier link. ErrSetupDone once a user exists, ErrLocalOff.
func (s *Service) SetupLink(ctx context.Context) (_ *Link, token string, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "user.setup_link")
	defer func() { endSpan(span, err) }()
	return s.newLink(ctx, "", PurposeSetup, false)
}

func (s *Service) newLink(ctx context.Context, handle string, purpose Purpose, revokeAll bool) (*Link, string, error) {
	l, token, err := s.buildLink(ctx, handle, purpose, revokeAll)
	if err != nil {
		return nil, "", err
	}
	if err := s.store.CreateLink(ctx, l); err != nil {
		return nil, "", err
	}
	s.linkCreated(ctx, l)
	return l, token, nil
}

func (s *Service) buildLink(ctx context.Context, handle string, purpose Purpose, revokeAll bool) (*Link, string, error) {
	if !s.opts.LocalAccounts {
		return nil, "", ErrLocalOff
	}
	token, err := newLinkToken()
	if err != nil {
		return nil, "", err
	}
	now := s.now()
	return &Link{
		UserHandle: handle,
		Purpose:    purpose,
		Hash:       HashKey(token),
		RevokeAll:  revokeAll,
		CreatedBy:  actorFrom(ctx, "admin"),
		CreatedAt:  now,
		ExpiresAt:  now.Add(s.linkTTL(purpose)),
	}, token, nil
}

func (s *Service) linkCreated(ctx context.Context, l *Link) {
	s.link(ctx, linkCreate, l.Purpose)
	s.record(ctx, l.CreatedBy, audit.InviteCreate, l.UserHandle, linkDetails(l))
}

func (s *Service) linkTTL(p Purpose) time.Duration {
	switch p {
	case PurposeInvite:
		return s.opts.Local.InviteTTL.Std()
	case PurposeReset:
		return s.opts.Local.ResetTTL.Std()
	default:
		return s.opts.SetupTTL
	}
}

func linkDetails(l *Link) map[string]string {
	d := map[string]string{
		"id": strconv.FormatInt(l.ID, 10), "purpose": string(l.Purpose),
		"expires_at": l.ExpiresAt.UTC().Format(time.RFC3339),
	}
	if l.UserHandle != "" {
		d["handle"] = l.UserHandle
	}
	if l.RevokeAll {
		d["revoke_all"] = "true"
	}
	return d
}

func (s *Service) Links(ctx context.Context) ([]Link, error) {
	return s.store.ListLinks(ctx, s.now())
}

// ErrLinkNotFound.
func (s *Service) RevokeLink(ctx context.Context, id int64) (err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "user.revoke_link")
	defer func() { endSpan(span, err) }()
	l, err := s.store.RevokeLink(ctx, id, s.now())
	if err != nil {
		return err
	}
	s.link(ctx, linkRevoke, l.Purpose)
	s.record(ctx, actorFrom(ctx, "admin"), audit.InviteRevoke, l.UserHandle, linkDetails(l))
	return nil
}

// Link changes nothing: chat applications fetch pasted links for a preview. The person is nil for PurposeSetup. ErrLinkNotFound for a malformed, unknown, used, revoked or expired link or a disabled person; ErrSetupDone for a setup link once the instance has users.
func (s *Service) Link(ctx context.Context, token string) (*Link, *User, error) {
	if !s.opts.LocalAccounts || !IsLinkToken(token) {
		return nil, nil, ErrLinkNotFound
	}
	l, u, err := s.store.GetLink(ctx, HashKey(token))
	if err != nil {
		return nil, nil, err
	}
	if !l.Live(s.now()) || (u != nil && u.DisabledAt != nil) {
		return nil, nil, ErrLinkNotFound
	}
	if l.Purpose == PurposeSetup {
		counts, err := s.store.CountUsers(ctx)
		if err != nil {
			return nil, nil, err
		}
		if len(counts) > 0 {
			return nil, nil, ErrSetupDone
		}
	}
	return l, u, nil
}

type RedeemRequest struct {
	Password string
	// Handle, Email and DisplayName describe the first admin (PurposeSetup only).
	Handle      string
	Email       string
	DisplayName string
}

// Redeem does not sign anyone in. A PurposeSetup link creates the first admin. A reset ends the person's browser sessions, and with Link.RevokeAll their keys, recovery codes, passkeys and OAuth grants. ErrLinkNotFound and ErrSetupDone as for Link; ErrWeakPassword and, for setup, ErrInvalidHandle, with the link left unused.
func (s *Service) Redeem(ctx context.Context, token string, req RedeemRequest) (_ *User, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "user.redeem_link")
	defer func() { endSpan(span, err) }()
	l, _, err := s.Link(ctx, token)
	if err != nil {
		return nil, err
	}
	if err := checkPolicy(req.Password, s.opts.Local.MinPasswordLength); err != nil {
		return nil, err
	}
	now := s.now()
	var first *User
	if l.Purpose == PurposeSetup {
		if err := ValidateHandle(req.Handle); err != nil {
			return nil, err
		}
		first = &User{
			Handle:      req.Handle,
			Email:       normalizeEmail(req.Email),
			DisplayName: CleanDisplayName(req.DisplayName),
			Role:        RoleAdmin,
			QuotaBytes:  s.opts.DefaultQuota,
			CreatedAt:   now,
		}
	}
	// Hashed only for a link that is live, so a made-up token costs a query
	// and not 64 MiB.
	hash, err := s.hashing.hash(ctx, req.Password)
	if err != nil {
		return nil, err
	}
	l, u, err := s.store.UseLink(ctx, l.Hash, now, hash, first)
	if err != nil {
		return nil, err
	}

	if first != nil {
		s.record(ctx, u.Handle, audit.UserCreate, u.Handle, map[string]string{
			"handle": u.Handle, "email": u.Email, "role": string(u.Role),
			"quota_bytes": strconv.FormatInt(u.QuotaBytes, 10), "via": "setup",
		})
	}
	s.link(ctx, linkUse, l.Purpose)
	s.record(ctx, u.Handle, audit.InviteUse, u.Handle, linkDetails(l))
	s.record(ctx, u.Handle, audit.PasswordSet, u.Handle, map[string]string{"handle": u.Handle, "via": string(l.Purpose)})
	if l.Purpose != PurposeReset {
		return u, nil
	}
	// The password is set and the link used whatever follows: an error here
	// tells the person to ask again, and the next reset repeats the
	// revocation.
	if l.RevokeAll {
		if err := s.store.RevokeAllKeys(ctx, u.Handle, now); err != nil {
			return nil, fmt.Errorf("user: reset %q: %w", u.Handle, err)
		}
		if err := s.store.DeleteRecoveryCodes(ctx, u.Handle); err != nil {
			return nil, fmt.Errorf("user: reset %q: %w", u.Handle, err)
		}
		if err := s.store.DeletePasskeys(ctx, u.Handle); err != nil {
			return nil, fmt.Errorf("user: reset %q: %w", u.Handle, err)
		}
		if s.opts.RevokeGrants != nil {
			if err := s.opts.RevokeGrants(ctx, u.Handle); err != nil {
				return nil, fmt.Errorf("user: reset %q: %w", u.Handle, err)
			}
		}
		return u, nil
	}
	if err := s.endSessions(ctx, u.Handle, 0); err != nil {
		return nil, fmt.Errorf("user: reset %q: %w", u.Handle, err)
	}
	return u, nil
}

func (s *Service) endSessions(ctx context.Context, handle string, keep int64) error {
	if s.opts.EndSessions == nil {
		return nil
	}
	return s.opts.EndSessions(ctx, handle, keep)
}

// Every refusal is ErrBadPassword and costs one hash, whether the name is unknown, the account has no password or is disabled, or the password is wrong. A hash made with other parameters than Options.Argon2 is renewed.
func (s *Service) CheckPassword(ctx context.Context, login, password string) (_ *User, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "user.check_password")
	defer func() { endSpan(span, err) }()
	u, stale, err := s.verify(ctx, login, password)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if stale {
		// Best effort: the old hash keeps working until a later sign-in
		// renews it.
		renewed, err := s.hashing.hash(ctx, password)
		if err == nil {
			err = s.store.SetPassword(ctx, u.Handle, renewed, now)
		}
		if err != nil {
			s.log.WarnContext(ctx, "user: renew password hash", "handle", u.Handle, "err", err)
		}
	}
	// The sign-in has succeeded; a stale last-used time is no reason to refuse it.
	if err := s.store.TouchPassword(ctx, u.Handle, now); err != nil {
		s.log.WarnContext(ctx, "user: touch password", "handle", u.Handle, "err", err)
	}
	return u, nil
}

// verify is CheckPassword without renewing the hash or recording a sign-in; stale reports other parameters than Options.Argon2.
func (s *Service) verify(ctx context.Context, login, password string) (_ *User, stale bool, err error) {
	if !s.opts.LocalAccounts {
		return nil, false, ErrBadPassword
	}
	u, err := s.byLogin(ctx, login)
	if err != nil {
		return nil, false, err
	}
	var hash string
	if u != nil && u.DisabledAt == nil {
		if hash, err = s.store.PasswordHash(ctx, u.Handle); err != nil {
			return nil, false, err
		}
	}
	// An over-long password cannot be anyone's, and is not worth hashing.
	if len(password) > maxPasswordBytes {
		hash, password = "", ""
	}
	ok, stale, err := s.hashing.verify(ctx, hash, password)
	if err != nil {
		return nil, false, fmt.Errorf("user: check password: %w", err)
	}
	if !ok {
		return nil, false, ErrBadPassword
	}
	return u, stale, nil
}

// HandleFor keys what is counted per account so a person's handle and email are one account; it says nothing to a sign-in form's caller. "" when login names nobody.
func (s *Service) HandleFor(ctx context.Context, login string) string {
	u, err := s.byLogin(ctx, login)
	if err != nil || u == nil {
		return ""
	}
	return u.Handle
}

// byLogin treats login holding "@" as an email, which no handle does.
func (s *Service) byLogin(ctx context.Context, login string) (*User, error) {
	login = normalizeEmail(login)
	if login == "" || len(login) > MaxLoginLen {
		return nil, nil
	}
	var (
		u   *User
		err error
	)
	if strings.Contains(login, "@") {
		u, err = s.store.GetUserByEmail(ctx, login)
	} else {
		u, err = s.store.GetUser(ctx, login)
	}
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return u, err
}

// MaxLoginLen is the longest email address (RFC 5321).
const MaxLoginLen = 254

// AccountKey is what failed attempts are counted under: the person login names (handle and email are one account), else the name as typed, folded and bounded so an unknown name earns its delays like a real one.
func (s *Service) AccountKey(ctx context.Context, login string) string {
	if handle := s.HandleFor(ctx, login); handle != "" {
		return handle
	}
	login = strings.ToLower(login)
	if len(login) > MaxLoginLen {
		login = login[:MaxLoginLen]
	}
	return login
}

// The caller has confirmed the person with ConfirmPassword or a passkey. Ends browser sessions except keep. Keys and OAuth grants stay. ErrNotFound, ErrDisabled, ErrWeakPassword, ErrLocalOff.
func (s *Service) ChangePasswordConfirmed(ctx context.Context, handle, next string, keep int64) (err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "user.change_password")
	defer func() { endSpan(span, err) }()
	if !s.opts.LocalAccounts {
		return ErrLocalOff
	}
	u, err := s.store.GetUser(ctx, handle)
	if err != nil {
		return err
	}
	if u.DisabledAt != nil {
		return ErrDisabled
	}
	return s.replacePassword(ctx, u.Handle, next, keep)
}

func (s *Service) replacePassword(ctx context.Context, handle, next string, keep int64) error {
	if err := checkPolicy(next, s.opts.Local.MinPasswordLength); err != nil {
		return err
	}
	hash, err := s.hashing.hash(ctx, next)
	if err != nil {
		return err
	}
	if err := s.store.SetPassword(ctx, handle, hash, s.now()); err != nil {
		return err
	}
	s.record(ctx, handle, audit.PasswordSet, handle, map[string]string{"handle": handle, "via": "change"})
	// A reset link made before the change would undo it.
	if err := s.store.RevokeUserLinks(ctx, handle, s.now()); err != nil {
		return fmt.Errorf("user: change password of %q: %w", handle, err)
	}
	if err := s.endSessions(ctx, handle, keep); err != nil {
		return fmt.Errorf("user: change password of %q: %w", handle, err)
	}
	return nil
}

func (s *Service) Accounts(ctx context.Context) ([]Account, error) {
	return s.store.ListAccounts(ctx, s.now())
}

type Person struct {
	User    User
	Account Account
}

// People is everyone, by handle, in two queries however many there are. What each owns
// is not here: it costs a read of their artifacts, so a caller asks for it page by page.
func (s *Service) People(ctx context.Context) ([]Person, error) {
	users, err := s.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := s.store.ListAccounts(ctx, s.now())
	if err != nil {
		return nil, err
	}
	byHandle := make(map[string]Account, len(accounts))
	for _, a := range accounts {
		byHandle[a.Handle] = a
	}
	out := make([]Person, len(users))
	for i, u := range users {
		out[i] = Person{User: u, Account: byHandle[u.Handle]}
	}
	return out, nil
}

const (
	// DefaultPageSize is how many people a page holds when the caller names no size.
	DefaultPageSize = 100
	MaxPageSize     = 1000
)

// PeoplePage is the people whose handles follow after, limit of them at most (0 is
// DefaultPageSize), and the handle to pass as after for the next page, "" on the last.
func (s *Service) PeoplePage(ctx context.Context, after string, limit int) (_ []Person, next string, err error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	limit = min(limit, MaxPageSize)
	people, err := s.People(ctx)
	if err != nil {
		return nil, "", err
	}
	from, _ := slices.BinarySearchFunc(people, after, func(p Person, handle string) int {
		if p.User.Handle <= handle {
			return -1
		}
		return 1
	})
	people = people[from:]
	if len(people) > limit {
		people = people[:limit]
		next = people[limit-1].User.Handle
	}
	return people, next, nil
}

// ErrNotFound.
func (s *Service) Account(ctx context.Context, handle string) (Account, error) {
	return s.store.GetAccount(ctx, handle, s.now())
}

// HashPassword is for a password that guards something other than an account (a share link), under the same parameters and hash bound. The caller checks its length. ErrBusy.
func (s *Service) HashPassword(ctx context.Context, password string) (string, error) {
	return s.hashing.hash(ctx, password)
}

// ErrBusy.
func (s *Service) VerifyPassword(ctx context.Context, hash, password string) (bool, error) {
	if hash == "" {
		return false, nil
	}
	ok, _, err := s.hashing.verify(ctx, hash, password)
	return ok, err
}

func (s *Service) MinPasswordLength() int { return s.opts.Local.MinPasswordLength }
