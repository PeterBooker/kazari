// Package session is the browser session of a control host (admin host or apex).
// The sign-in host hands over a single-use code that the host redeems for a
// cookie only it receives, so the cookie means a person at one of Kazari's own
// pages, never an artifact's script. Forms carry a token bound to the session;
// the host decides what the person may do, on every request.
package session

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/cookie"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/seal"
	"github.com/PeterBooker/kazari/internal/signin"
)

// ErrSignIn: the code is unknown, used, expired or was started in another browser.
var ErrSignIn = errors.New("session: sign-in not completed")

// ErrSignInExpired is the ErrSignIn of a browser without the nonce cookie: the sign-in took
// longer than signin.NonceTTL, or began in another browser.
var ErrSignInExpired = fmt.Errorf("%w: no nonce cookie", ErrSignIn)

// Provider is implemented by signin.Service, whose methods return
// signin.ErrNotFound for a code or token that names nothing live.
type Provider interface {
	Redeem(ctx context.Context, code, host, nonce string) (signin.View, error)
	ControlSession(ctx context.Context, host, token string) (signin.ControlSession, error)
	SignOut(ctx context.Context, host, token string) error
	// LinkCode is a single-use code that signs handle in, for a person the host itself identified.
	LinkCode(ctx context.Context, handle string) (string, error)
}

type Options struct {
	Host string
	// Cookie names the session cookie before the __Host- prefix; the nonce and flash cookies derive theirs from it.
	Cookie    string
	SignInURL string
	// InsecureCookies drops Secure and the __Host- prefix, for plain http on this machine.
	InsecureCookies bool
	Now             func() time.Time
	Telemetry       instrument.Providers
}

type Manager struct {
	p       Provider
	opts    Options
	auth    auth.Sessions
	once    *seal.Once
	cookies cookie.Host
	signIn  signin.Client
}

func New(p Provider, opts Options) *Manager {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	cookies := cookie.Host{Insecure: opts.InsecureCookies}
	return &Manager{p: p, opts: opts, auth: auth.NewSessions(opts.Telemetry), once: seal.NewOnce(onceTTL, opts.Now),
		cookies: cookies, signIn: signin.Client{SignInURL: opts.SignInURL, Cookies: cookies, NonceCookie: opts.Cookie + "_nonce"}}
}

type Session struct {
	signin.ControlSession
	token string
	host  string
	m     *Manager
}

const (
	flashTTL = time.Minute
	// maxFlash bounds a flash code: a word the page maps to a sentence, never text of its own.
	maxFlash = 48
)

// Get returns nil when the browser has no live session: the sign-in ended or
// expired, the person was disabled, or their API key is no longer active.
func (m *Manager) Get(r *http.Request) (*Session, error) {
	token := m.cookies.Get(r, m.opts.Cookie)
	if token == "" {
		return nil, nil
	}
	cs, err := m.p.ControlSession(r.Context(), m.opts.Host, token)
	if errors.Is(err, signin.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Session{ControlSession: cs, token: token, host: m.opts.Host, m: m}, nil
}

// Presented reports whether the request carries a session cookie, live or not,
// which tells an ended session from a browser that never had one.
func (m *Manager) Presented(r *http.Request) bool {
	return m.cookies.Get(r, m.opts.Cookie) != ""
}

// SignIn reuses the browser's current nonce cookie so that several tabs can sign in at once.
func (m *Manager) SignIn(w http.ResponseWriter, r *http.Request, returnTo string) {
	m.signIn.Start(w, r, m.opts.Host, signin.ReturnPath(returnTo), nil, http.StatusFound)
}

// Open returns ErrSignIn when the code does not open a session in this browser.
// The nonce cookie stays until it expires: another tab's sign-in may still be on its way back with it.
func (m *Manager) Open(w http.ResponseWriter, r *http.Request) (*Session, string, error) {
	ctx := r.Context()
	nonce := m.signIn.Nonce(r)
	v, err := m.p.Redeem(ctx, r.URL.Query().Get("code"), m.opts.Host, nonce)
	if errors.Is(err, signin.ErrNotFound) {
		if nonce == "" {
			return nil, "", ErrSignInExpired
		}
		return nil, "", ErrSignIn
	}
	if err != nil {
		return nil, "", err
	}
	cs, err := m.p.ControlSession(ctx, m.opts.Host, v.Token)
	if errors.Is(err, signin.ErrNotFound) {
		return nil, "", ErrSignIn
	}
	if err != nil {
		return nil, "", err
	}
	m.cookies.Set(w, m.opts.Cookie, v.Token, v.ExpiresAt.Sub(m.opts.Now()))
	return &Session{ControlSession: cs, token: v.Token, host: m.opts.Host, m: m}, signin.ReturnPath(v.Path), nil
}

// Handoff signs the browser in as handle, whom this host just identified
// itself (e.g. by a redeemed link), through the sign-in host. If the code opens
// nothing, the sign-in page asks for handle's password.
func (m *Manager) Handoff(ctx context.Context, w http.ResponseWriter, r *http.Request, handle, returnTo string) error {
	code, err := m.p.LinkCode(ctx, handle)
	if err != nil {
		return err
	}
	m.signIn.Start(w, r, m.opts.Host, signin.ReturnPath(returnTo), url.Values{signin.ParamHandoff: {code}, "login": {handle}}, http.StatusSeeOther)
	return nil
}

func (m *Manager) End(w http.ResponseWriter, r *http.Request) error {
	if token := m.cookies.Get(r, m.opts.Cookie); token != "" {
		if err := m.p.SignOut(r.Context(), m.opts.Host, token); err != nil {
			return err
		}
	}
	m.cookies.Delete(w, m.opts.Cookie)
	return nil
}

// FormToken is derived from the session cookie, which script cannot read and no
// other host can set, but is not the cookie itself, so leaked markup leaks no session.
func (s *Session) FormToken() string {
	mac := hmac.New(sha256.New, []byte(s.token))
	mac.Write([]byte("kazari form token " + s.host))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Session) ValidForm(token string) bool {
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.FormToken())) == 1
}

// SetFlash drops anything that is not a short word of a-z, 0-9, - and _: a flash
// never carries a secret or text an attacker chose.
func (m *Manager) SetFlash(w http.ResponseWriter, code string) {
	if !flashCode(code) {
		return
	}
	m.cookies.Set(w, m.opts.Cookie+"_flash", code, flashTTL)
}

func (m *Manager) Flash(w http.ResponseWriter, r *http.Request) string {
	ck, err := r.Cookie(m.cookies.Name(m.opts.Cookie + "_flash"))
	if err != nil {
		return ""
	}
	m.cookies.Delete(w, m.opts.Cookie+"_flash")
	if !flashCode(ck.Value) {
		return ""
	}
	return ck.Value
}

func flashCode(s string) bool {
	if s == "" || len(s) > maxFlash {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
