// Package gate guards gated artifacts on their own hosts. Access is the host-only
// HttpOnly __Host-kazari_view cookie, set only here: a view session token or a share
// link token. A sign-in ends only on the MCP host, since member script runs here.
package gate

import (
	"context"
	_ "embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/cookie"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/theme"
	"github.com/PeterBooker/kazari/internal/user"
)

const (
	Prefix       = "/" + artifact.ReservedDir + "/"
	CallbackPath = Prefix + "callback" // ?code=: the end of a sign-in
	SharePath    = artifact.SharePath  // ?token=: opens a share link; a POST gives its password
	SignOutPath  = Prefix + "signout"
)

// Cookie names before the __Host- prefix. The nonce binds a sign-in to the browser that
// started it; the share cookie keeps a link token off the address bar.
const (
	viewCookie  = "kazari_view"
	nonceCookie = "kazari_nonce"
	shareCookie = "kazari_share"
	shareTTL    = 10 * time.Minute // as long as typing a password may take
)

// pageCSP is for this package's pages, not the artifact's.
const pageCSP = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'"

// Every method returns signin.ErrNotFound for a code or token that does not grant access.
type Sessions interface {
	Redeem(ctx context.Context, code, host, nonce string) (signin.View, error)
	Reader(ctx context.Context, host, token string) (signin.Reader, error)
	EndView(ctx context.Context, host, token string) error
}

// Methods return artifact.ErrLinkNotFound for a token or cookie that does not open slug,
// and UnlockShareLink artifact.ErrForbidden for a wrong password.
type Links interface {
	CheckShareLink(ctx context.Context, slug, cookie string) (*artifact.ShareLink, error)
	// FindShareLink counts no use.
	FindShareLink(ctx context.Context, slug, token string) (*artifact.ShareLink, error)
	// OpenShareLink returns "" for a link that asks for a password first.
	OpenShareLink(ctx context.Context, slug, token string) (*artifact.ShareLink, string, error)
	UnlockShareLink(ctx context.Context, slug, token, password string) (*artifact.ShareLink, string, error)
}

type Options struct {
	// SignInURL, e.g. https://mcp.art.example.com/oauth/signin.
	SignInURL string
	// SignOutURL, e.g. https://mcp.art.example.com/oauth/signout.
	SignOutURL string
	// InsecureCookies is for development over plain http.
	InsecureCookies bool
	// Keys opens a gated page for a read-only API key in Authorization, for tests and
	// screenshots. Nil takes no key. It must be an auth.Recognizer (user.Service is one) to
	// tell a key from another bearer token.
	Keys auth.Authenticator
	// Now defaults to time.Now.
	Now func() time.Time
	// Logger defaults to slog.Default().
	Logger    *slog.Logger
	Telemetry instrument.Providers
}

type Gate struct {
	sessions Sessions
	links    Links
	opts     Options
	log      *slog.Logger
	cookies  cookie.Host
	signIn   signin.Client
	keys     auth.PageKeys
	requests metric.Int64Counter
	// results are built once because every page view passes the gate.
	results map[string][]metric.AddOption
	// guessDelay backs off one address's wrong guesses at a link's password; linkDelay,
	// which lets many more go first, all addresses together.
	guessDelay, linkDelay *ratelimit.Backoff
}

// Waits between guesses: a few cost nothing, then each failure doubles the wait up to linkMaxDelay. The link's
// own count starts afresh linkWindow after its first failure, so one address, held to a guess a minute, never
// reaches linkFreeFailures.
const (
	guessFreeFailures = 3
	linkFreeFailures  = 30
	linkWindow        = 15 * time.Minute
	linkBaseDelay     = time.Second
	linkMaxDelay      = time.Minute
)

// Values of kazari.gate.result.
const (
	resultPublic    = string(ViaPublic)
	resultMember    = string(ViaMember)
	resultShareLink = string(ViaShareLink)
	resultAPIKey    = string(ViaKey)
	resultRedirect  = "redirect"
	resultDenied    = "denied"
)

const resultKey = attribute.Key("kazari.gate.result")

const scope = "github.com/PeterBooker/kazari/internal/gate"

//go:embed page.html
var pageHTML string

var pageTmpl = template.Must(theme.Templates().New("page").Parse(pageHTML))

func New(sessions Sessions, links Links, opts Options) *Gate {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	results := map[string][]metric.AddOption{}
	for _, r := range []string{resultPublic, resultMember, resultShareLink, resultAPIKey, resultRedirect, resultDenied} {
		results[r] = []metric.AddOption{metric.WithAttributes(resultKey.String(r))}
	}
	backoff := func(free int, window time.Duration, scope string) *ratelimit.Backoff {
		return ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: free, Base: linkBaseDelay, Max: linkMaxDelay, Window: window,
			Now: opts.Now, Scope: scope, Telemetry: opts.Telemetry})
	}
	cookies := cookie.Host{Insecure: opts.InsecureCookies}
	return &Gate{sessions: sessions, links: links, opts: opts, log: log, results: results,
		cookies: cookies, keys: auth.NewPageKeys(opts.Telemetry), signIn: signin.Client{SignInURL: opts.SignInURL, Cookies: cookies, NonceCookie: nonceCookie},
		requests: instrument.Handle(opts.Telemetry.Meter(scope).Int64Counter("kazari.gate.requests",
			metric.WithUnit("{request}"), metric.WithDescription("Requests for artifact pages by what the gate decided."))),
		guessDelay: backoff(guessFreeFailures, 0, ratelimit.ScopeIP), linkDelay: backoff(linkFreeFailures, linkWindow, ratelimit.ScopeAccount)}
}

// Allow returns who was let in, or answers the request and returns false. host is the
// artifact host's label (<slug> or <slug>--v<N>). Public and unlisted artifacts are
// allowed unless staged; a share link opens a staged version only when it names it. A
// navigation is sent to sign in (or shown a page linking there when another host opened
// it without a click); anything else gets 401, and a key that does not open the page is
// told why.
func (g *Gate) Allow(w http.ResponseWriter, r *http.Request, p *artifact.Published, host string) (Access, bool) {
	if !p.Gated() {
		g.decided(r.Context(), resultPublic)
		return Access{Via: ViaPublic}, true
	}
	a, refusal, err := g.admitted(r, p, host, true)
	if err != nil {
		g.fail(w, r, "check access", "host", host, err)
		return Access{}, false
	}
	if a.Via != "" {
		g.decided(r.Context(), string(a.Via))
		return a, true
	}
	// A key's holder is a tool: say what is wrong with the key, not sign in.
	if refusal != nil {
		g.decided(r.Context(), resultDenied)
		if refusal.text == privateRefusal && middleware.Navigation(r) {
			g.page(w, r, refusal.status, page{Title: "This page is private",
				Message: "Only its owner and the admins of this Kazari instance can open it. Ask its owner to share it with members."})
			return Access{}, false
		}
		g.deny(w, r, refusal.status, refusal.text)
		return Access{}, false
	}
	if middleware.Navigation(r) && middleware.Unprompted(r) {
		g.decided(r.Context(), resultDenied)
		g.page(w, r, http.StatusOK, page{Title: "Sign in to open this page",
			Message: "This page is only open to members of this Kazari instance, and to the people its owner shares it with.",
			Link:    signin.ReturnPath(r.URL.RequestURI()), LinkText: "Sign in"})
		return Access{}, false
	}
	if middleware.Navigation(r) {
		g.decided(r.Context(), resultRedirect)
		setNoStore(w.Header())
		g.signIn.Start(w, r, host, r.URL.RequestURI(), nil, http.StatusFound)
		return Access{}, false
	}
	g.decided(r.Context(), resultDenied)
	body := "This page is only open to members of this Kazari instance. Open it in a browser to sign in, " +
		"or ask its owner for a share link.\n"
	if p.Staged {
		body = "This version is not published yet, and only members of this Kazari instance can open it. " +
			"Open it in a browser to sign in.\n"
	}
	g.deny(w, r, http.StatusUnauthorized, body)
	return Access{}, false
}

func (g *Gate) deny(w http.ResponseWriter, r *http.Request, status int, body string) {
	hdr := w.Header()
	setNoStore(hdr)
	hdr.Set("Content-Type", "text/plain; charset=utf-8")
	hdr.Set("X-Robots-Tag", "noindex")
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}

// SignIn returns the visitor to path on host through a page that asks nobody to sign
// in: a member is known to the comment layer only once they have.
func (g *Gate) SignIn(w http.ResponseWriter, r *http.Request, host, path string) {
	setNoStore(w.Header())
	g.signIn.Start(w, r, host, signin.ReturnPath(path), nil, http.StatusFound)
}

// Admits answers nothing and counts nothing, unlike Allow.
func (g *Gate) Admits(r *http.Request, p *artifact.Published, host string) (bool, error) {
	a, _, err := g.admitted(r, p, host, false)
	return a.Via != "", err
}

// Viewer returns a zero Access for nobody. Like Admits it answers nothing and counts
// nothing.
func (g *Gate) Viewer(r *http.Request, p *artifact.Published, host string) (Access, error) {
	a, _, err := g.admitted(r, p, host, false)
	return a, err
}

func (g *Gate) decided(ctx context.Context, result string) {
	g.requests.Add(ctx, 1, g.results[result]...)
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(resultKey.String(result))
	}
}

type refusal struct {
	status int
	text   string
}

// admitted tries the key, then the view cookie. A zero Access means neither opens host,
// with why for a refused key. count counts the key's authentication.
func (g *Gate) admitted(r *http.Request, p *artifact.Published, host string, count bool) (Access, *refusal, error) {
	// Only a key-shaped token: any other Authorization is a proxy's, and the request stands on its cookie.
	if token, ok := auth.BearerToken(r); ok && g.opts.Keys != nil && auth.CredentialType(g.opts.Keys, token) == auth.SourceAPIKey {
		a, refused, who, err := g.byKey(r.Context(), token, p)
		switch {
		case err != nil || !count:
		case refused == nil:
			g.keys.Record(r.Context(), auth.ResultOK, &who)
		case refused.status == http.StatusUnauthorized:
			g.keys.Record(r.Context(), auth.ResultInvalid, nil)
		default:
			g.keys.Record(r.Context(), auth.ResultForbidden, nil)
		}
		return a, refused, err
	}
	return g.byCookie(r, p, host)
}

// byKey refuses a key that could change anything: a browser-driving tool sends the
// header to every address the page loads from. It counts the scopes the key was issued
// with, so lowering its owner's role and raising it again cannot make it write.
func (g *Gate) byKey(ctx context.Context, token string, p *artifact.Published) (Access, *refusal, auth.Principal, error) {
	who, err := g.opts.Keys.Authenticate(ctx, token)
	switch {
	case errors.Is(err, auth.ErrInvalidToken):
		return Access{}, &refusal{http.StatusUnauthorized,
			"The key in Authorization is not a valid API key of this Kazari instance: it may have expired or been revoked.\n"}, who, nil
	case err != nil:
		return Access{}, nil, who, err
	case who.Source != auth.SourceAPIKey || !slices.Equal(who.KeyScopes, []string{auth.ScopeRead}):
		return Access{}, &refusal{http.StatusForbidden,
			"The key in Authorization can do more than read. A page opens only for a key that holds " + auth.ScopeRead +
				" alone, because a browser sends the header to every address the page loads from.\n"}, who, nil
	case !artifact.MatchSlug(who.Slugs, p.Slug):
		return Access{}, &refusal{http.StatusForbidden, "The key in Authorization is restricted to other pages.\n"}, who, nil
	case !opensPrivate(p, who.Handle, who.Role == string(user.RoleAdmin)):
		return Access{}, &refusal{http.StatusForbidden, privateRefusal}, who, nil
	}
	return Access{Via: ViaKey, Handle: who.Handle}, nil, who, nil
}

// byCookie refuses a signed-in member a private page that is not theirs: sending them to
// sign in would bring them straight back, round and round.
func (g *Gate) byCookie(r *http.Request, p *artifact.Published, host string) (Access, *refusal, error) {
	view := g.cookies.Get(r, viewCookie)
	if view == "" {
		return Access{}, nil, nil
	}
	if !artifact.IsLinkCookie(view) {
		rd, err := g.sessions.Reader(r.Context(), host, view)
		switch {
		case errors.Is(err, signin.ErrNotFound):
			return Access{}, nil, nil
		case err != nil:
			return Access{}, nil, err
		}
		if !opensPrivate(p, rd.Handle, rd.Admin) {
			return Access{}, &refusal{http.StatusForbidden, privateRefusal}, nil
		}
		return Access{Via: ViaMember, Handle: rd.Handle,
			NoReview: rd.ByKey && !slices.Contains(rd.KeyScopes, auth.ScopeReview)}, nil, nil
	}
	l, err := g.links.CheckShareLink(r.Context(), p.Slug, view)
	switch {
	case errors.Is(err, artifact.ErrLinkNotFound):
		return Access{}, nil, nil
	case err != nil:
		return Access{}, nil, err
	case !linkOpens(l, p):
		return Access{}, nil, nil
	}
	return Access{Via: ViaShareLink, Link: l.Prefix, LinkLabel: l.Label, MayComment: l.MayComment}, nil, nil
}

const privateRefusal = "This page is private: it opens only for its owner and admins.\n"

// opensPrivate: a private page opens for its owner and admins alone; any other
// page for every member.
func opensPrivate(p *artifact.Published, handle string, admin bool) bool {
	return p.Visibility != artifact.Private || admin || (handle != "" && handle == p.Owner)
}

// A link opens a staged version only when it names that version.
func linkOpens(l *artifact.ShareLink, p *artifact.Published) bool {
	return !p.Staged || l.Version == p.VersionNumber
}

func (g *Gate) ServeReserved(w http.ResponseWriter, r *http.Request, p *artifact.Published, host string) {
	switch r.URL.Path {
	case CallbackPath, SharePath, SignOutPath:
		middleware.SetRoute(r.Context(), r.URL.Path)
	}
	switch r.URL.Path {
	case CallbackPath:
		if g.method(w, r, http.MethodGet) {
			g.callback(w, r, host)
		}
	case SharePath:
		if g.method(w, r, http.MethodGet, http.MethodPost) {
			g.share(w, r, p)
		}
	case SignOutPath:
		if g.method(w, r, http.MethodGet, http.MethodPost) {
			g.signOut(w, r, host)
		}
	default:
		g.page(w, r, http.StatusNotFound, page{Title: "Not found", Message: "There is nothing at this address."})
	}
}

// HEAD is not implied: these paths change state, and a link scanner's HEAD must not.
func (g *Gate) method(w http.ResponseWriter, r *http.Request, allowed ...string) bool {
	if slices.Contains(allowed, r.Method) {
		return true
	}
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	g.page(w, r, http.StatusMethodNotAllowed, page{Title: "Method not allowed", Message: "This address only opens in a browser."})
	return false
}

// callback leaves the nonce cookie: another tab's sign-in may still be coming back with it.
func (g *Gate) callback(w http.ResponseWriter, r *http.Request, host string) {
	nonce := g.signIn.Nonce(r)
	v, err := g.sessions.Redeem(r.Context(), r.URL.Query().Get("code"), host, nonce)
	if errors.Is(err, signin.ErrNotFound) && nonce == "" {
		g.page(w, r, http.StatusBadRequest, page{Title: "Sign-in took too long",
			Message: "A sign-in has to end within " + minutes(signin.NonceTTL) + " of opening the sign-in page, in the same browser, with cookies allowed for this site. " +
				"Open the page again: if you signed in, you are not asked for your password again.",
			Link: "/", LinkText: "Open the page again"})
		return
	}
	if errors.Is(err, signin.ErrNotFound) {
		g.page(w, r, http.StatusBadRequest, page{Title: "Sign-in failed",
			Message: "This sign-in has expired, was already used or was started in another browser.",
			Link:    "/", LinkText: "Open the page again"})
		return
	}
	if err != nil {
		g.fail(w, r, "redeem", "host", host, err)
		return
	}
	g.cookies.Set(w, viewCookie, v.Token, v.ExpiresAt.Sub(g.opts.Now()))
	// Set as is: http.Redirect's path cleaning can turn a path on this host into
	// another host's in a browser.
	setNoStore(w.Header())
	w.Header().Set("Location", signin.ReturnPath(v.Path))
	w.WriteHeader(http.StatusFound)
}

// share's view cookie lasts until the link expires, and the browser goes on without the
// token in its address bar or history. A link with a password moves its token to a
// short-lived cookie and returns without it, to a password form.
func (g *Gate) share(w http.ResponseWriter, r *http.Request, p *artifact.Published) {
	if r.Method == http.MethodPost {
		g.unlock(w, r, p)
		return
	}
	token, fromAddress := r.URL.Query().Get("token"), true
	if token == "" {
		token, fromAddress = g.cookies.Get(r, shareCookie), false
	}
	// Before the link is opened, which counts a use of it.
	if _, ok := g.linkFits(w, r, p, token); !ok {
		g.cookies.Delete(w, shareCookie)
		return
	}
	l, cookie, err := g.links.OpenShareLink(r.Context(), p.Slug, token)
	switch {
	case err != nil:
		g.cookies.Delete(w, shareCookie)
		g.linkFailed(w, r, p, err)
	case cookie != "":
		g.opened(w, l, cookie)
	case fromAddress:
		g.cookies.Set(w, shareCookie, token, min(shareTTL, l.ExpiresAt.Sub(g.opts.Now())))
		setNoStore(w.Header())
		w.Header().Set("Location", SharePath)
		w.WriteHeader(http.StatusSeeOther)
	default:
		g.page(w, r, http.StatusOK, g.passwordPage(l, ""))
	}
}

// unlock waits as long as the guesses before it demand.
func (g *Gate) unlock(w http.ResponseWriter, r *http.Request, p *artifact.Published) {
	if !middleware.SameHost(r) {
		g.page(w, r, http.StatusForbidden, page{Title: "Request rejected", Message: "This form was not sent from this page."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUnlockBytes)
	if err := r.ParseForm(); err != nil {
		g.page(w, r, http.StatusBadRequest, page{Title: "Request rejected", Message: "The form could not be read."})
		return
	}
	token, password := g.cookies.Get(r, shareCookie), r.PostForm.Get("password")
	if !artifact.IsLinkToken(token) {
		g.page(w, r, http.StatusForbidden, page{Title: "This page was open too long",
			Message: "The password form works for " + minutes(shareTTL) + " after the link is opened, so the password was not checked. Open the link you were sent again."})
		return
	}
	l, ok := g.linkFits(w, r, p, token)
	if !ok {
		g.cookies.Delete(w, shareCookie)
		return
	}
	if password == "" {
		g.page(w, r, http.StatusBadRequest, g.passwordPage(l, "Enter the password."))
		return
	}
	link := p.Slug + " " + strings.SplitN(token, "_", 3)[1]
	guess := link + " " + ratelimit.IPKey(r)
	attempt, wait := ratelimit.BeginPair(r.Context(), g.guessDelay, guess, g.linkDelay, link)
	if wait > 0 {
		w.Header().Set("Retry-After", ratelimit.RetryAfter(wait))
		g.page(w, r, http.StatusTooManyRequests, g.passwordPage(l, "Too many tries. Try again in "+ratelimit.WaitText(wait)+"."))
		return
	}
	opened, cookie, err := g.links.UnlockShareLink(r.Context(), p.Slug, token, password)
	switch {
	case errors.Is(err, artifact.ErrForbidden):
		attempt.Failed()
		g.page(w, r, http.StatusForbidden, g.passwordPage(l, "That password is not right."))
	case errors.Is(err, user.ErrBusy):
		attempt.Done()
		w.Header().Set("Retry-After", "5")
		g.page(w, r, http.StatusServiceUnavailable, g.passwordPage(l, "The server is busy. Try again in a moment."))
	case errors.Is(err, context.Canceled):
		attempt.Done() // the visitor left; there is no one to answer
	case err != nil:
		attempt.Done()
		g.cookies.Delete(w, shareCookie)
		g.linkFailed(w, r, p, err)
	default:
		attempt.Done()
		g.guessDelay.Reset(guess)
		g.cookies.Delete(w, shareCookie)
		g.opened(w, opened, cookie)
	}
}

// linkFits answers the request itself when the link does not open p on this host.
func (g *Gate) linkFits(w http.ResponseWriter, r *http.Request, p *artifact.Published, token string) (*artifact.ShareLink, bool) {
	l, err := g.links.FindShareLink(r.Context(), p.Slug, token)
	if err != nil {
		g.linkFailed(w, r, p, err)
		return nil, false
	}
	if linkOpens(l, p) {
		return l, true
	}
	g.page(w, r, http.StatusForbidden, page{Title: "Not published yet",
		Message: "This version of the page is not published yet, and this share link was not made for it.",
		Link:    "/", LinkText: "Sign in to open it"})
	return nil, false
}

// maxUnlockBytes bounds the form: artifact.ShareLinkPasswordMax four-byte characters, encoded.
const maxUnlockBytes = 16 << 10

func (g *Gate) opened(w http.ResponseWriter, l *artifact.ShareLink, cookie string) {
	g.cookies.Set(w, viewCookie, cookie, l.ExpiresAt.Sub(g.opts.Now()))
	setNoStore(w.Header())
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusFound)
}

func (g *Gate) linkFailed(w http.ResponseWriter, r *http.Request, p *artifact.Published, err error) {
	if errors.Is(err, artifact.ErrLinkNotFound) {
		g.page(w, r, http.StatusForbidden, page{Title: "Link not valid",
			Message: "This share link has expired or was revoked. Ask the person who sent it for a new one."})
		return
	}
	g.fail(w, r, "open share link", "slug", p.Slug, err)
}

// passwordPage states the share cookie's lifetime, which a link that expires sooner cuts short.
func (g *Gate) passwordPage(l *artifact.ShareLink, problem string) page {
	help := "Enter it within " + minutes(shareTTL) + " of opening the link."
	if left := l.ExpiresAt.Sub(g.opts.Now()); left < shareTTL {
		help = "Enter it before the link expires, within " + minutes(max(time.Minute, (left+time.Minute-1).Truncate(time.Minute))) + "."
	}
	return page{Title: "Enter the password",
		Message: "This page needs the password that came with its link.",
		Unlock:  &unlockForm{Action: SharePath, Error: problem, Help: help}}
}

// signOut can only end this host's view session and drop its cookie (a share link's
// too). Script here passes the same-origin check and could read a token from the form, so
// a sign-in ends only on the MCP host's page, which every answer links to. A sign-in that
// goes on opens this host again with no prompt, so the pages say so.
func (g *Gate) signOut(w http.ResponseWriter, r *http.Request, host string) {
	const everywhere = "Sign out of this Kazari instance"
	if r.Method == http.MethodGet {
		if g.cookies.Get(r, viewCookie) == "" {
			g.page(w, r, http.StatusOK, page{Title: "Not signed in here",
				Message: "This browser has not opened this page signed in.",
				Link:    g.opts.SignOutURL, LinkText: everywhere})
			return
		}
		g.page(w, r, http.StatusOK, page{Title: "Sign out",
			Message: "This ends this browser's access to this page only. Any sign-in to this Kazari instance stays, and opens the page again with no prompt.",
			Form:    SignOutPath, Link: g.opts.SignOutURL, LinkText: everywhere})
		return
	}
	if !middleware.SameHost(r) {
		g.page(w, r, http.StatusForbidden, page{Title: "Request rejected", Message: "This form was not sent from this page."})
		return
	}
	if view := g.cookies.Get(r, viewCookie); view != "" && !artifact.IsLinkCookie(view) {
		if err := g.sessions.EndView(r.Context(), host, view); err != nil {
			g.fail(w, r, "end view", "host", host, err)
			return
		}
	}
	g.cookies.Delete(w, viewCookie)
	g.page(w, r, http.StatusOK, page{Title: "Signed out of this page",
		Message: "This browser's access to this page has ended. Any sign-in to this Kazari instance is still active.",
		Link:    g.opts.SignOutURL, LinkText: everywhere})
}

// fail logs errors that are not the visitor's doing and shows a page that says nothing about them.
func (g *Gate) fail(w http.ResponseWriter, r *http.Request, what, key, value string, err error) {
	g.log.ErrorContext(r.Context(), "gate: "+what, key, value, "err", err)
	g.page(w, r, http.StatusInternalServerError, page{Title: "Something went wrong", Message: "Please try again later."})
}

type page struct {
	Title, Message string
	Link, LinkText string      // an optional link under the message
	Form           string      // the action of a sign-out button, if any
	Unlock         *unlockForm // the password form of a share link, if any
}

type unlockForm struct {
	Action string
	Error  string // why the last try failed, if it did
	Help   string
}

func (g *Gate) page(w http.ResponseWriter, r *http.Request, status int, p page) {
	var b strings.Builder
	if err := pageTmpl.Execute(&b, p); err != nil {
		g.log.ErrorContext(r.Context(), "gate: render page", "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	hdr := w.Header()
	setNoStore(hdr)
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("Content-Security-Policy", pageCSP)
	hdr.Set("X-Frame-Options", "DENY")
	hdr.Set("X-Robots-Tag", "noindex")
	hdr.Set("Content-Length", strconv.Itoa(b.Len()))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(b.String()))
	}
}

func minutes(d time.Duration) string {
	if d == time.Minute {
		return "a minute"
	}
	return strconv.Itoa(int(d/time.Minute)) + " minutes"
}

// setNoStore: redirects and pages here carry codes and tokens in their URLs.
func setNoStore(h http.Header) {
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
}
