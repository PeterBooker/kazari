// Package signin is the browser sign-in host for every other host: one session cookie on the MCP host, and per host a single-use code redeemed in-process (Redeem) for a cookie only that host gets.
// An artifact host can end only its own view session (EndView) because member-authored script runs there; a control host ends the whole sign-in (SignOut).
package signin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/cookie"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/passkey"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/user"
)

const (
	PathSignIn  = "/oauth/signin"
	PathSignOut = "/oauth/signout"
	PathRecover = "/oauth/recover"
	// PathAssets serves the stylesheet, script and fonts; the pages allow their own origin only.
	PathAssets = "/oauth/assets/"

	// Control host labels. "@" is in no artifact label.
	HostAdmin   = "@admin"   // the dashboard, at admin.public_url
	HostAccount = "@account" // the account pages, on the apex
	controlMark = "@"

	ParamHandoff = "handoff"
	ParamConfirm = "confirm"

	// StatePrefix tells a browser sign-in's upstream state from an MCP client's authorization; "." is not in base64url.
	StatePrefix = "v."

	ParamWith = "with"
	WithKey   = "key"
)

const ActionSignIn = "oauth.signin"

const (
	ViaOIDC     = "oidc"
	ViaAPIKey   = "api_key"
	ViaPassword = "password"
	ViaPasskey  = "passkey"
	ViaLink     = "link"
)

var (
	ErrNotFound = errors.New("signin: not found")
	ErrCodeUsed = errors.New("signin: code already used")
)

type Request struct {
	ID               string
	Binding          string // hash of the browser's sign-in cookie
	Nonce            string
	UpstreamVerifier string
	Host             string // host label: <slug>, <slug>--v<N> or a control host
	Path             string // where to return to on that host
	NonceHash        string // S256 of the host's nonce cookie
	ExpiresAt        time.Time
}

// Only its hash is stored.
type Session struct {
	ID         int64
	Hash       string
	Browser    string // hash of the browser's sign-in cookie; "" links no sessions
	UserHandle string
	KeyPrefix  string // the API key that signed in; "" after a password or identity-provider sign-in
	CreatedAt  time.Time
	ExpiresAt  time.Time
	// UserDisabled is whether the person is disabled now, read with the
	// session.
	UserDisabled bool
}

// Only its hash is stored; single use.
type ViewCode struct {
	Hash      string
	SessionID int64
	Host      string
	Path      string
	NonceHash string
	ExpiresAt time.Time
	UsedAt    *time.Time
}

// Only its hash is stored.
type ViewSession struct {
	ID           int64
	Hash         string
	SessionID    int64
	Host         string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	UserHandle   string
	KeyPrefix    string
	UserDisabled bool
}

type View struct {
	Token     string
	ExpiresAt time.Time
	Path      string
}

type ControlSession struct {
	Handle    string
	KeyPrefix string
	SessionID int64
	ExpiresAt time.Time
	User      *user.User
	// capped at the person's role; nil without a key.
	KeyScopes []string
}

type Reader struct {
	Handle string
	// KeyScopes are capped at the person's role.
	ByKey     bool
	KeyScopes []string
}

type Store interface {
	CreateSignIn(ctx context.Context, r *Request) error
	// ErrNotFound.
	GetSignIn(ctx context.Context, id string) (*Request, error)
	// DeleteSignIn removes a sign-in. ErrNotFound when it is already gone,
	// so of two callbacks racing for one sign-in only one proceeds.
	DeleteSignIn(ctx context.Context, id string) error

	// user.ErrNotFound for an unknown handle.
	CreateSession(ctx context.Context, s *Session) error
	// ErrNotFound.
	GetSession(ctx context.Context, hash string) (*Session, error)
	// ErrNotFound.
	GetSessionByID(ctx context.Context, id int64) (*Session, error)
	// Also removes every session with the same non-empty Browser, with their codes and view sessions.
	DeleteSession(ctx context.Context, id int64) error
	// Spares the session with id keep and those of the same browser; 0 spares none.
	DeleteUserSessions(ctx context.Context, handle string, keep int64) (int, error)
	CountSessions(ctx context.Context, handle string, now time.Time) (int, error)

	CreateViewCode(ctx context.Context, c *ViewCode) error
	// Leaves the code as it is. ErrNotFound.
	GetViewCode(ctx context.Context, hash string) (*ViewCode, error)
	// Atomic. ErrNotFound for an unknown code, ErrCodeUsed for a second use.
	ConsumeViewCode(ctx context.Context, hash string, at time.Time) (*ViewCode, error)

	CreateViewSession(ctx context.Context, v *ViewSession) error
	// Returns the session's user and key prefix. ErrNotFound.
	GetViewSession(ctx context.Context, hash string) (*ViewSession, error)
	// Leaves the session.
	DeleteViewSession(ctx context.Context, hash string) error

	DeleteExpired(ctx context.Context, now time.Time) (int, error)
}

type Users interface {
	// ActiveUser returns user.ErrNotFound for a person who is unknown or
	// disabled.
	ActiveUser(ctx context.Context, handle string) (*user.User, error)
	AccountKey(ctx context.Context, login string) string
	// ResolveIdentity returns user.ErrNotProvisioned or user.ErrDisabled
	// for a person who may not sign in.
	ResolveIdentity(ctx context.Context, id auth.Identity) (*user.User, error)
}

type Keys interface {
	auth.Authenticator
	// KeyStatus returns user.ErrKeyNotFound for an unknown prefix.
	KeyStatus(ctx context.Context, prefix string) (user.KeyStatus, error)
}

type Passwords interface {
	// CheckPassword returns the person whose handle or email login is, if
	// the password is theirs, and user.ErrBadPassword for every refusal.
	CheckPassword(ctx context.Context, login, password string) (*user.User, error)
}

type Passkeys interface {
	SignIn() (passkey.Ceremony, error)
	// Verify returns the person whose passkey answered the ceremony token
	// names: passkey.ErrExpired for a token that is not live,
	// passkey.ErrRejected for an answer that is not accepted.
	Verify(ctx context.Context, token, response string) (*user.User, error)
}

// A provider with a Ready method that returns an error cannot sign anyone in yet, and the pages say so.
type IdentityProvider interface {
	// AuthURL takes the S256 PKCE challenge.
	AuthURL(state, nonce, codeChallenge string) string
	Exchange(ctx context.Context, code, nonce, codeVerifier string) (auth.Identity, error)
}

// Keys, Passwords, Passkeys, IdP and Audit may be nil. With an identity provider Passwords and Passkeys are unused; Passkeys needs Passwords.
type Deps struct {
	Users     Users
	Keys      Keys
	Passwords Passwords
	Passkeys  Passkeys
	IdP       IdentityProvider
	Audit     audit.Recorder
	// ViewCallback returns the URL where a browser sign-in ends on an artifact host, and whether the label names one. Nil signs in for no artifact host.
	ViewCallback func(host string) (string, bool)
	// Nil counts every artifact host as ViewComment.
	ViewHost func(ctx context.Context, host string) (ViewNeed, error)
	// ControlCallback is built from configuration, never from a request.
	ControlCallback func(host string) (string, bool)
}

type ViewNeed int

const (
	// No code is issued; the browser goes to the page.
	ViewOpen ViewNeed = iota
	// A host anyone may read, whose comment layer a sign-in names the person on: an already signed-in browser is asked first.
	ViewComment
	// Only a sign-in opens it: an already signed-in browser goes on at once.
	ViewMembers
)

type Options struct {
	// Forms must come from it.
	Origin string
	// Empty RecoverURL leaves the password form's recovery link out.
	RecoverURL string
	// SessionTTL (default 12h) also ends every view session it opens. ViewCodeTTL defaults to 1m, RequestTTL to 10m.
	SessionTTL, ViewCodeTTL, RequestTTL time.Duration
	// Drops Secure and the __Host- prefix, for plain-http development.
	InsecureCookies bool
	Now             func() time.Time
	Logger          *slog.Logger
	Telemetry       instrument.Providers
}

const (
	DefaultSessionTTL  = 12 * time.Hour
	DefaultViewCodeTTL = time.Minute
	DefaultRequestTTL  = 10 * time.Minute
)

// Failed password sign-ins slow the next: three wrong passwords per account, or ten per address (maybe a whole office), are free; then the wait doubles from 1s to 1m. Nobody is locked out.
const (
	accountFreeFailures = 3
	ipFreeFailures      = 10
	signInBaseDelay     = time.Second
	signInMaxDelay      = time.Minute
)

type Service struct {
	store     Store
	users     Users
	keys      Keys
	passwords Passwords // nil with an identity provider
	passkeys  Passkeys  // nil without passwords
	idp       IdentityProvider
	audit     audit.Recorder
	view      func(host string) (string, bool)
	viewHost  func(ctx context.Context, host string) (ViewNeed, error)
	control   func(host string) (string, bool)
	opts      Options
	now       func() time.Time
	log       *slog.Logger
	cookies   cookie.Host
	pages     *Pages
	tracer    trace.Tracer
	signIns   signInCounter

	accountDelay, ipDelay *ratelimit.Backoff
}

func New(store Store, d Deps, opts Options) *Service {
	if d.Audit == nil {
		d.Audit = audit.Nop{}
	}
	if opts.SessionTTL <= 0 {
		opts.SessionTTL = DefaultSessionTTL
	}
	if opts.ViewCodeTTL <= 0 {
		opts.ViewCodeTTL = DefaultViewCodeTTL
	}
	if opts.RequestTTL <= 0 {
		opts.RequestTTL = DefaultRequestTTL
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	// Built-in accounts or an identity provider, never both.
	passwords, passkeys := d.Passwords, d.Passkeys
	if d.IdP != nil {
		passwords = nil
	}
	if passwords == nil {
		passkeys = nil
	}
	backoff := func(free int, scope string) *ratelimit.Backoff {
		return ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: free, Base: signInBaseDelay, Max: signInMaxDelay,
			Now: opts.Now, Scope: scope, Telemetry: opts.Telemetry})
	}
	return &Service{
		store: store, users: d.Users, keys: d.Keys, passwords: passwords, passkeys: passkeys, idp: d.IdP, audit: d.Audit,
		view: d.ViewCallback, viewHost: d.ViewHost, control: d.ControlCallback,
		opts: opts, now: opts.Now, log: opts.Logger, cookies: cookie.Host{Insecure: opts.InsecureCookies},
		pages: NewPages(opts.Origin, nil), tracer: opts.Telemetry.Tracer(scope), signIns: newSignInCounter(opts.Telemetry.Meter(scope)),
		accountDelay: backoff(accountFreeFailures, ratelimit.ScopeAccount), ipDelay: backoff(ipFreeFailures, ratelimit.ScopeIP),
	}
}

func (s *Service) Passwords() bool { return s.passwords != nil }

// nonce is the host's nonce cookie, whose S256 the code carries, so a code only works in the browser that asked. ErrNotFound for an unknown, used, expired or foreign code, a mismatched nonce or a dead session; the code is used up in every case.
// A missing or malformed nonce never matches: a code made for the S256 of "" would otherwise sign in any browser without a nonce cookie as whoever made it.
func (s *Service) Redeem(ctx context.Context, code, host, nonce string) (_ View, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "oauth.redeem")
	defer func() { instrument.End(span, err, redeemCode(err)) }()
	if len(code) != tokenLen {
		return View{}, ErrNotFound
	}
	c, err := s.store.ConsumeViewCode(ctx, hashSecret(code), s.now())
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrCodeUsed) {
		return View{}, ErrNotFound
	}
	if err != nil {
		return View{}, fmt.Errorf("signin: redeem: %w", err)
	}
	if !s.now().Before(c.ExpiresAt) || c.Host != host || !validNonce(nonce) ||
		subtle.ConstantTimeCompare([]byte(s256(nonce)), []byte(c.NonceHash)) != 1 {
		return View{}, ErrNotFound
	}
	sess, err := s.store.GetSessionByID(ctx, c.SessionID)
	if errors.Is(err, ErrNotFound) {
		return View{}, ErrNotFound
	}
	if err != nil {
		return View{}, fmt.Errorf("signin: redeem: %w", err)
	}
	key, err := s.live(ctx, sess.UserHandle, sess.KeyPrefix, sess.ExpiresAt, sess.UserDisabled)
	if err != nil {
		return View{}, fmt.Errorf("signin: redeem: %w", err)
	}
	if !key.live {
		return View{}, ErrNotFound
	}
	token := randomString(secretBytes)
	v := &ViewSession{Hash: hashSecret(token), SessionID: sess.ID, Host: host, CreatedAt: s.now(), ExpiresAt: sess.ExpiresAt}
	if err := s.store.CreateViewSession(ctx, v); err != nil {
		return View{}, fmt.Errorf("signin: redeem: %w", err)
	}
	return View{Token: token, ExpiresAt: v.ExpiresAt, Path: c.Path}, nil
}

// hostHandoff is the sign-in host itself, which no host's Redeem names.
const hostHandoff = "@signin"

// LinkCode is a single-use code that signs handle in at the sign-in host, for a person a host just identified (redeemed a link, chose a password). It travels as the handoff parameter; the browser then gets its one sign-in session as with a password.
func (s *Service) LinkCode(ctx context.Context, handle string) (string, error) {
	now := s.now()
	expires := now.Add(s.opts.ViewCodeTTL)
	// A code belongs to a session; this one holds the person until the
	// code is used, and opens nothing itself.
	anchor := &Session{Hash: hashSecret(randomString(secretBytes)), UserHandle: handle, CreatedAt: now, ExpiresAt: expires}
	if err := s.store.CreateSession(ctx, anchor); err != nil {
		return "", fmt.Errorf("signin: link code: %w", err)
	}
	code := randomString(secretBytes)
	if err := s.store.CreateViewCode(ctx, &ViewCode{Hash: hashSecret(code), SessionID: anchor.ID, Host: hostHandoff, ExpiresAt: expires}); err != nil {
		return "", fmt.Errorf("signin: link code: %w", err)
	}
	return code, nil
}

// ErrNotFound unless the view session exists for host, is unexpired and its sign-in session is live.
func (s *Service) Viewer(ctx context.Context, host, token string) (string, error) {
	rd, err := s.Reader(ctx, host, token)
	return rd.Handle, err
}

// Like Viewer, and reports whether an API key opened the session.
func (s *Service) Reader(ctx context.Context, host, token string) (Reader, error) {
	v, err := s.viewSession(ctx, host, token)
	if err != nil {
		return Reader{}, err
	}
	key, err := s.live(ctx, v.UserHandle, v.KeyPrefix, v.ExpiresAt, v.UserDisabled)
	if err != nil {
		return Reader{}, fmt.Errorf("signin: viewer: %w", err)
	}
	if !key.live {
		return Reader{}, ErrNotFound
	}
	return Reader{Handle: v.UserHandle, ByKey: v.KeyPrefix != "", KeyScopes: key.scopes}, nil
}

// ErrNotFound as for Viewer. What the person may do there is the host's to decide, on every request.
func (s *Service) ControlSession(ctx context.Context, host, token string) (ControlSession, error) {
	v, err := s.viewSession(ctx, host, token)
	if err != nil {
		return ControlSession{}, err
	}
	key, err := s.live(ctx, v.UserHandle, v.KeyPrefix, v.ExpiresAt, v.UserDisabled)
	if err != nil {
		return ControlSession{}, fmt.Errorf("signin: control session: %w", err)
	}
	if !key.live {
		return ControlSession{}, ErrNotFound
	}
	u, err := s.users.ActiveUser(ctx, v.UserHandle)
	if errors.Is(err, user.ErrNotFound) {
		return ControlSession{}, ErrNotFound
	}
	if err != nil {
		return ControlSession{}, fmt.Errorf("signin: control session: %w", err)
	}
	return ControlSession{Handle: v.UserHandle, KeyPrefix: v.KeyPrefix, SessionID: v.SessionID, ExpiresAt: v.ExpiresAt,
		User: u, KeyScopes: key.scopes}, nil
}

// Ends the session, every session of the same browser and every view session they opened. An unknown token is not an error.
func (s *Service) SignOut(ctx context.Context, host, token string) error {
	v, err := s.viewSession(ctx, host, token)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.store.DeleteSession(ctx, v.SessionID)
}

// Its sign-in session and other hosts' view sessions stay. An unknown token is not an error.
func (s *Service) EndView(ctx context.Context, host, token string) error {
	v, err := s.viewSession(ctx, host, token)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.store.DeleteViewSession(ctx, v.Hash)
}

// Leaves tokens alone so connected applications keep working. The session with id keep stays; 0 keeps none.
func (s *Service) EndSessions(ctx context.Context, handle string, keep int64) (err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "oauth.end_sessions")
	defer func() { instrument.End(span, err, "") }()
	n, err := s.store.DeleteUserSessions(ctx, handle, keep)
	if err != nil {
		return err
	}
	if n > 0 {
		s.record(ctx, actorFrom(ctx, handle), audit.SessionRevoke, handle, map[string]string{"user": handle, "sessions": strconv.Itoa(n)})
	}
	return nil
}

func (s *Service) CountSessions(ctx context.Context, handle string) (int, error) {
	return s.store.CountSessions(ctx, handle, s.now())
}

func (s *Service) Cleanup(ctx context.Context) (int, error) {
	return s.store.DeleteExpired(ctx, s.now())
}

// viewSession loads the view session token names on host. ErrNotFound.
func (s *Service) viewSession(ctx context.Context, host, token string) (*ViewSession, error) {
	if len(token) != tokenLen {
		return nil, ErrNotFound
	}
	v, err := s.store.GetViewSession(ctx, hashSecret(token))
	if err != nil {
		return nil, err
	}
	if v.Host != host {
		return nil, ErrNotFound
	}
	return v, nil
}

type keyState struct {
	live    bool       // the session may be used: see live
	expires *time.Time // nil when the key never expires
	scopes  []string   // what the key acts with now
}

// live is the check every use makes: unexpired, person not disabled and, for an API-key sign-in, key still active, the person's own and unrestricted.
func (s *Service) live(ctx context.Context, handle, keyPrefix string, expires time.Time, disabled bool) (keyState, error) {
	if !s.now().Before(expires) || disabled {
		return keyState{}, nil
	}
	return s.key(ctx, keyPrefix, handle)
}

// Prefix "" (password or identity-provider sign-in) is live and unbounded; an unknown, inactive, restricted or foreign key is not live.
func (s *Service) key(ctx context.Context, prefix, handle string) (keyState, error) {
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
	if !st.Active || st.Handle != handle || len(st.Slugs) > 0 {
		return keyState{}, nil
	}
	return keyState{live: true, expires: st.ExpiresAt, scopes: st.Scopes}, nil
}

func (s *Service) record(ctx context.Context, actor, action, subject string, details map[string]string) {
	// A lost audit row must not fail the request.
	if err := s.audit.Record(ctx, audit.Event{At: s.now(), Actor: actor, Action: action, Subject: subject, Details: details}); err != nil {
		s.log.WarnContext(ctx, "signin: audit", "action", action, "err", err)
	}
}

func actorFrom(ctx context.Context, fallback string) string {
	if p, ok := auth.FromContext(ctx); ok && p.Handle != "" {
		return p.Handle
	}
	return fallback
}

// redeemCode keeps an unknown or expired code (a stale tab) out of the internal errors.
func redeemCode(err error) string {
	if errors.Is(err, ErrNotFound) {
		return "not_found"
	}
	return ""
}

// ReturnPath returns p if it is a path on the same host (not "//", no backslash or control character, at most 2048 bytes), else "/".
// A backslash is refused anywhere: browsers read it as "/" and cleaning "/x/../\h" leaves "/\h"; browsers send one as %5C so no real path holds one.
func ReturnPath(p string) string {
	if p == "" || p[0] != '/' || len(p) > maxReturnPath || strings.HasPrefix(p, "//") {
		return "/"
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f || p[i] == '\\' {
			return "/"
		}
	}
	return p
}

const maxReturnPath = 2048

// nonceLen is 32 bytes, base64url.
const nonceLen = 43

var nonceValue = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func validNonce(v string) bool { return len(v) == nonceLen && nonceValue.MatchString(v) }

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

func s256(v string) string {
	h := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func withQuery(raw string, v url.Values) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	maps.Copy(q, v)
	u.RawQuery = q.Encode()
	return u.String()
}
