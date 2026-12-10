// Package account serves the pages a person opens for themselves on the apex under
// /account/. A link page (setup, invite, reset) needs no session: the link is the
// credential, moved from the address into a short-lived cookie, which the form's POST
// uses up. The account page needs the apex session, and every form carries its token.
package account

import (
	"context"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/cookie"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/passkey"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/session"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/theme"
	"github.com/PeterBooker/kazari/internal/user"
)

const Prefix = "/account/"

// CallbackPath is where a sign-in for the apex ends (signin.HostAccount's callback).
const CallbackPath = Prefix + "callback"

const (
	assetPrefix   = Prefix + "assets/"
	sessionCookie = "kazari_account"
	linkCookie    = "kazari_link"
	// linkCookieTTL is how long a person has to choose a password; the link itself lives on.
	linkCookieTTL  = 15 * time.Minute
	maxFormBytes   = 64 << 10
	formTokenField = session.FormField
)

// Waits after wrong link tokens and wrong current passwords: five free, then doubling from a second to a minute.
// Wrong current passwords and recovery codes for one account, from every address together, have thirty free within
// fifteen minutes: more than one address can send in that time.
const (
	freeFailures            = 5
	accountWideFreeFailures = 30
	accountWideWindow       = 15 * time.Minute
	baseDelay               = time.Second
	maxDelay                = time.Minute
)

// Grants lists and ends what a person's sign-ins left behind: apps (oauth.Service) and browser sessions (signin.Service).
type Grants interface {
	// ListGrants returns each connected app as its newest live refresh token; FamilyID names the grant.
	ListGrants(ctx context.Context, handle string) ([]oauth.Token, error)
	RevokeGrant(ctx context.Context, id int64) error
	GetClient(ctx context.Context, id string) (*oauth.Client, error)
	EndSessions(ctx context.Context, handle string, keep int64) error
}

// Pages is implemented by artifact.Service.
type Pages interface {
	List(ctx context.Context, actor artifact.Actor, q artifact.ListQuery) (artifact.ListPage, error)
	Get(ctx context.Context, actor artifact.Actor, slug string) (*artifact.Artifact, []artifact.Version, error)
	SetVisibility(ctx context.Context, actor artifact.Actor, slug, v string) (*artifact.Artifact, error)
	Publish(ctx context.Context, actor artifact.Actor, slug string, version int) (*artifact.Artifact, error)
	MarkStale(ctx context.Context, actor artifact.Actor, slug string, grace time.Duration) (*artifact.Artifact, error)
	UnmarkStale(ctx context.Context, actor artifact.Actor, slug string) (*artifact.Artifact, error)
	Delete(ctx context.Context, actor artifact.Actor, slug string, hard bool) error
	Update(ctx context.Context, actor artifact.Actor, req artifact.UpdateRequest) (*artifact.Artifact, *artifact.Version, error)
}

// Sharing is implemented by artifact.ShareLinks.
type Sharing interface {
	Create(ctx context.Context, actor artifact.Actor, slug string, req artifact.LinkRequest) (*artifact.ShareLink, string, error)
	ListShareLinks(ctx context.Context, actor artifact.Actor, slug string) ([]artifact.ShareLink, error)
	RevokeShareLink(ctx context.Context, actor artifact.Actor, slug, prefix string) error
}

// Users is implemented by user.Service.
type Users interface {
	Account(ctx context.Context, handle string) (user.Account, error)
	ConfirmPassword(ctx context.Context, handle, password string) error
	ChangePasswordConfirmed(ctx context.Context, handle, next string, keep int64) error
	MinPasswordLength() int
	// AccountKey is what failed password attempts of login count under.
	AccountKey(ctx context.Context, login string) string
	NewRecoveryCodes(ctx context.Context, handle string) ([]string, error)
	Recover(ctx context.Context, login, code, password string) (*user.User, error)
	Passkeys(ctx context.Context, handle string) ([]user.Passkey, error)
	RemovePasskey(ctx context.Context, handle string, id int64) error
	IssueKey(ctx context.Context, req user.IssueKeyRequest) (*user.APIKey, string, error)
	ListKeys(ctx context.Context, handle string) ([]user.APIKey, error)
	RevokeKey(ctx context.Context, ref user.KeyRef) error
	RotateKey(ctx context.Context, ref user.KeyRef, overlap time.Duration) (*user.APIKey, string, *user.APIKey, error)
	Link(ctx context.Context, token string) (*user.Link, *user.User, error)
	Redeem(ctx context.Context, token string, req user.RedeemRequest) (*user.User, error)
}

// Passkeys is implemented by passkey.Service.
type Passkeys interface {
	Registration(ctx context.Context, u *user.User) (passkey.Ceremony, error)
	Register(ctx context.Context, u *user.User, token, response, name string) (*user.Passkey, error)
	Confirmation(ctx context.Context, u *user.User) (passkey.Ceremony, bool, error)
	Confirm(ctx context.Context, u *user.User, token, response string) error
}

// Audit, Artifacts and Passkeys may be nil; the account page then omits their sections.
// ShareLinks is set whenever Artifacts is.
type Deps struct {
	Sessions   session.Provider
	Users      Users
	Grants     Grants
	Artifacts  Pages
	ShareLinks Sharing
	// Comments may be nil, leaving out the inbox and counts.
	Comments Comments
	// Views may be nil, leaving out page views.
	Views    Views
	Audit    audit.Reader
	Passkeys Passkeys
	Links    artifact.Links
	Logger   *slog.Logger
}

type Options struct {
	// URL is the apex origin, such as https://art.example.com; the origin check uses it, never a request's Host.
	URL string
	// SignInURL, e.g. https://mcp.art.example.com/oauth/signin.
	SignInURL string
	// AdminURL is where the first admin goes after setup; "" when the dashboard is off.
	AdminURL string
	// MCPURL and APIURL appear in the snippets shown with a new key.
	MCPURL, APIURL string
	// LocalAccounts turns the link pages and the password section on.
	LocalAccounts bool
	// MaxShareLinkTTL is the longest a share link may live; 0 is the
	// artifact service's default.
	MaxShareLinkTTL time.Duration
	// MaxKeyTTL, when set, is the longest a key may live.
	MaxKeyTTL time.Duration
	// InsecureCookies is for development over plain http.
	InsecureCookies bool
	Now             func() time.Time
	Telemetry       instrument.Providers
}

type server struct {
	d       Deps
	o       Options
	now     func() time.Time
	log     *slog.Logger
	sess    *session.Manager
	cookies cookie.Host
	tmpl    *template.Template
	assets  theme.Assets
	host    string // of Options.URL, shown at the foot of a page
	// linkCSP's form submits on to the sign-in host or dashboard; recoverCSP's to the sign-in host.
	linkCSP, recoverCSP string

	// linkDelay counts wrong link tokens per client address; passwordDelay counts wrong
	// current passwords and recovery codes.
	linkDelay     *ratelimit.Backoff
	passwordDelay *ratelimit.Guesses
}

//go:embed templates/*.html
var templateFS embed.FS

func New(d Deps, o Options) http.Handler {
	if o.Now == nil {
		o.Now = time.Now
	}
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	backoff := func(scope string) *ratelimit.Backoff {
		return ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: freeFailures, Base: baseDelay, Max: maxDelay,
			Now: o.Now, Scope: scope, Telemetry: o.Telemetry})
	}
	s := &server{
		d: d, o: o, now: o.Now, log: log,
		sess: session.New(d.Sessions, session.Options{
			Host: signin.HostAccount, Cookie: sessionCookie, SignInURL: o.SignInURL, InsecureCookies: o.InsecureCookies, Now: o.Now,
			Telemetry: o.Telemetry,
		}),
		cookies:   cookie.Host{Insecure: o.InsecureCookies},
		tmpl:      template.Must(theme.Templates().Funcs(funcs).ParseFS(templateFS, "templates/*.html")),
		assets:    theme.URLs(assetPrefix),
		linkDelay: backoff(ratelimit.ScopeIP),
		passwordDelay: ratelimit.NewGuesses(backoff(ratelimit.ScopeIP), ratelimit.GuessOptions{Free: freeFailures,
			NameFree: accountWideFreeFailures, NameWindow: accountWideWindow, Base: baseDelay, Max: maxDelay,
			Now: o.Now, Telemetry: o.Telemetry}),
	}
	if u, err := url.Parse(o.URL); err == nil {
		s.host = u.Host
	}
	s.linkCSP = middleware.PageCSPFor(o.SignInURL, o.AdminURL)
	s.recoverCSP = middleware.PageCSPFor(o.SignInURL)

	mux := http.NewServeMux()
	mux.Handle("GET "+assetPrefix, theme.Handler(assetPrefix))
	pages := middleware.Pages(o.URL)
	handle := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, noStore(pages(fn)))
	}
	if o.LocalAccounts {
		for _, p := range []user.Purpose{user.PurposeInvite, user.PurposeReset, user.PurposeSetup} {
			handle("GET "+Prefix+string(p), s.linkPage(p))
			handle("POST "+Prefix+string(p), s.redeemLink(p))
		}
		handle("POST "+Prefix+"password", s.signedIn(s.changePassword))
		handle("POST "+Prefix+"recovery-codes", s.signedIn(s.once(s.newRecoveryCodes)))
		if d.Passkeys != nil {
			handle("POST "+Prefix+"passkeys", s.signedIn(s.addPasskey))
			handle("POST "+Prefix+"passkeys/{id}/remove", s.signedIn(s.removePasskey))
		}
		handle("GET "+Prefix+"recover", s.recoverPage)
		handle("POST "+Prefix+"recover", s.recover)
	}
	handle("POST "+Prefix+"sessions/end", s.signedIn(s.endSessions))
	handle("GET "+CallbackPath, s.callback)
	handle("GET /account", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, Prefix, http.StatusMovedPermanently)
	})
	handle("GET "+Prefix+"{$}", s.signedIn(s.accountPage))
	handle("POST "+Prefix+"signout", s.signOut)
	handle("POST "+Prefix+"keys", s.signedIn(s.once(s.issueKey)))
	if d.Artifacts != nil {
		s.pageRoutes(handle)
		s.commentRoutes(handle)
	}
	handle("GET "+Prefix+"keys/{prefix}/rotate", s.signedIn(s.rotatePage))
	handle("POST "+Prefix+"keys/{prefix}/rotate", s.signedIn(s.once(s.rotateKey)))
	handle("GET "+Prefix+"keys/{prefix}/revoke", s.signedIn(s.revokeKeyPage))
	handle("POST "+Prefix+"keys/{prefix}/revoke", s.signedIn(s.revokeKey))
	handle("GET "+Prefix+"apps/{id}/revoke", s.signedIn(s.revokeAppPage))
	handle("POST "+Prefix+"apps/{id}/revoke", s.signedIn(s.revokeApp))
	handle(Prefix, func(w http.ResponseWriter, r *http.Request) { s.message(w, r, http.StatusNotFound, "not-found") })
	return middleware.Routed(mux)
}

// noStore: pages show keys and sessions, and some answer a link's token.
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

type visit struct {
	sess *session.Session
	user *user.User
}

// signedIn runs fn as the person whose session the request carries. Without one a page
// load goes to sign in and anything else is refused; a form must carry the session's token.
func (s *server) signedIn(fn func(http.ResponseWriter, *http.Request, visit)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		form := r.Method != http.MethodGet && r.Method != http.MethodHead
		sess, r, err := s.sess.Guard(w, r, form, member)
		switch {
		case errors.Is(err, session.ErrSignInStarted):
			return
		case errors.Is(err, session.ErrSignedOut):
			s.message(w, r, http.StatusUnauthorized, "unauthorized")
			return
		case errors.Is(err, session.ErrBadForm):
			s.message(w, r, http.StatusBadRequest, "bad-form")
			return
		case errors.Is(err, session.ErrFormToken):
			s.message(w, r, http.StatusForbidden, "forbidden")
			return
		case err != nil:
			s.fail(w, r, "load session", err)
			return
		}
		fn(w, r, visit{sess: sess, user: sess.User})
	}
}

// member: member scopes at most, whatever the role, since nothing here acts as an admin;
// after a key sign-in, that key's.
func member(sess *session.Session) (auth.Principal, bool) {
	scopes := auth.MemberScopes
	if sess.KeyPrefix != "" {
		scopes = slices.DeleteFunc(slices.Clone(auth.MemberScopes), func(sc string) bool { return !slices.Contains(sess.KeyScopes, sc) })
	}
	u := sess.User
	return auth.Principal{Handle: u.Handle, Scopes: scopes, Source: auth.SourceSession, KeyID: sess.KeyPrefix, QuotaBytes: u.QuotaBytes}, true
}

// once runs fn, which makes a key shown once, only for a form sent for the
// first time: a reload of the page that showed the key sends it again.
func (s *server) once(fn func(http.ResponseWriter, *http.Request, visit)) func(http.ResponseWriter, *http.Request, visit) {
	return func(w http.ResponseWriter, r *http.Request, v visit) {
		switch err := v.sess.Claim(r.PostForm.Get(session.OnceField)); {
		case errors.Is(err, session.ErrFormUsed):
			s.message(w, r, http.StatusConflict, "form-used")
		case err != nil:
			s.message(w, r, http.StatusForbidden, "form-expired")
		default:
			fn(w, r, v)
		}
	}
}

type base struct {
	Assets    theme.Assets
	Host      string
	FormToken string
	Once      string // the single-use value of a form that makes a key
	Person    string // the signed-in person's name
	Handle    string
	Role      string
}

// Door's title is an argument so it is written in the template with every other string.
func (b base) Door(title string) theme.Page {
	return theme.Page{Title: title, Assets: b.Assets}
}

// Shell: label names its navigation and nav its one destination.
func (b base) Shell(title, label, nav string) theme.Shell {
	return theme.Shell{
		Title:   title,
		Assets:  b.Assets,
		Home:    Prefix,
		Host:    b.Host,
		Label:   label,
		Nav:     []theme.Link{{Label: nav, Href: Prefix, Current: true}},
		Person:  b.Person,
		Detail:  b.Handle + " · " + b.Role,
		SignOut: theme.Form{Action: Prefix + "signout", Hidden: map[string]string{formTokenField: b.FormToken}},
	}
}

func (s *server) base() base {
	return base{Assets: s.assets, Host: s.host}
}

func (s *server) baseFor(v visit) base {
	b := s.base()
	b.FormToken = v.sess.FormToken()
	b.Once = v.sess.Once()
	b.Handle, b.Role = v.user.Handle, string(v.user.Role)
	b.Person = v.user.DisplayName
	if b.Person == "" {
		b.Person = v.user.Handle
	}
	return b
}

func (s *server) render(w http.ResponseWriter, r *http.Request, status int, name string, data any) {
	if code := httpx.PageCode(status); code != "" {
		middleware.SetErrorCode(r.Context(), code)
	}
	if err := theme.Render(w, r, s.tmpl, name, status, data); err != nil {
		s.log.ErrorContext(r.Context(), "account: render page", "page", name, "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}

// messagePage says one thing; Kind picks its words in the template.
type messagePage struct {
	base
	Kind    string
	Seconds int // of a wait
	// Text is the artifact service's refusal sentence; Back the page to return to.
	Text, Back string
}

func (s *server) message(w http.ResponseWriter, r *http.Request, status int, kind string) {
	s.render(w, r, status, "message", messagePage{base: s.base(), Kind: kind})
}

func (s *server) wait(w http.ResponseWriter, r *http.Request, d time.Duration) {
	secs := max(1, int((d+time.Second-1)/time.Second))
	w.Header().Set("Retry-After", ratelimit.RetryAfter(d))
	s.render(w, r, http.StatusTooManyRequests, "message", messagePage{base: s.base(), Kind: "wait", Seconds: secs})
}

// busy: the server is hashing as many passwords as it does at once. Nothing changed, and
// the same form works later.
func (s *server) busy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "5")
	s.message(w, r, http.StatusServiceUnavailable, "busy")
	middleware.SetErrorCode(r.Context(), errcode.Busy)
}

// fail logs errors that are not the person's doing and shows a page that says nothing about them.
func (s *server) fail(w http.ResponseWriter, r *http.Request, what string, err error) {
	s.log.ErrorContext(r.Context(), "account: "+what, "err", err)
	s.message(w, r, http.StatusInternalServerError, "error")
}

// done redirects to the account page with flash as its confirmation.
func (s *server) done(w http.ResponseWriter, r *http.Request, flash string) {
	s.sess.SetFlash(w, flash)
	http.Redirect(w, r, Prefix, http.StatusSeeOther)
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	_, err := s.sess.Callback(w, r)
	if errors.Is(err, session.ErrSignInExpired) {
		s.message(w, r, http.StatusBadRequest, "signin-expired")
		return
	}
	if errors.Is(err, session.ErrSignIn) {
		s.message(w, r, http.StatusBadRequest, "signin-failed")
		return
	}
	if err != nil {
		s.fail(w, r, "redeem sign-in", err)
	}
}

// signOut ends the sign-in on every host, even for an already-ended session.
func (s *server) signOut(w http.ResponseWriter, r *http.Request) {
	switch err := s.sess.SignOut(w, r); {
	case errors.Is(err, session.ErrBadForm), errors.Is(err, session.ErrFormToken):
		s.message(w, r, http.StatusForbidden, "forbidden")
	case err != nil:
		s.fail(w, r, "sign out", err)
	default:
		s.message(w, r, http.StatusOK, "signed-out")
	}
}

var funcs = template.FuncMap{
	"scopeWords": func(sc string) string {
		if w := scopeWords[sc]; w != "" {
			return w
		}
		return sc
	},
	"rfc3339": func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"stamp":   func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") },

	"linkMinutes":   func() int { return int(linkCookieTTL / time.Minute) },
	"signInMinutes": func() int { return int(signin.NonceTTL / time.Minute) },
}
