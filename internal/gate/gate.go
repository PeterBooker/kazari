// Package gate guards gated artifacts (visibility members) on their own
// hosts. It decides whether a request may see the page, sends a browser
// without access to sign in at the MCP host, and answers the paths every
// artifact host reserves under /.kazari/: the end of a sign-in, share links
// and leaving this host. It cannot end a sign-in: member-authored script
// runs on these hosts, so that happens only on the MCP host.
//
// A visitor's access is one host-only cookie, __Host-kazari_view, set by
// this package and by nothing else: either a view session token from a
// sign-in (signin.Service checks it, for this host only) or the token of a
// share link for this artifact. It is HttpOnly, so the artifact's own
// script cannot read it, and the __Host- prefix stops a sibling artifact
// from planting one with a Domain attribute.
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
	"github.com/PeterBooker/kazari/internal/views"
)

// Reserved paths on every artifact host.
const (
	Prefix       = "/" + artifact.ReservedDir + "/"
	CallbackPath = Prefix + "callback" // ?code=: the end of a sign-in
	SharePath    = Prefix + "share"    // ?token=: opens a share link; a POST gives its password
	SignOutPath  = Prefix + "signout"
)

// Cookie names before the __Host- prefix: the visitor's access, the nonce
// that binds a sign-in to the browser that started it, and the token of a
// share link whose password form is open, kept off the address bar.
const (
	viewCookie  = "kazari_view"
	nonceCookie = "kazari_nonce"
	shareCookie = "kazari_share"
	shareTTL    = 10 * time.Minute // as long as typing a password may take
)

// pageCSP is the policy of the pages this package serves on an artifact
// host; they are the instance's, not the artifact's.
const pageCSP = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'"

// Sessions checks and creates view sessions for signed-in people.
// signin.Service implements it; every method returns signin.ErrNotFound for
// a code or token that does not grant access.
type Sessions interface {
	Redeem(ctx context.Context, code, host, nonce string) (signin.View, error)
	Viewer(ctx context.Context, host, token string) (string, error)
	EndView(ctx context.Context, host, token string) error
}

// Links checks share links. artifact.ShareLinks implements it; every method
// returns artifact.ErrLinkNotFound for a token or cookie that does not open
// slug, and UnlockShareLink artifact.ErrForbidden for a wrong password.
type Links interface {
	CheckShareLink(ctx context.Context, slug, cookie string) (*artifact.ShareLink, error)
	// FindShareLink returns the link a token is of, and counts no use.
	FindShareLink(ctx context.Context, slug, token string) (*artifact.ShareLink, error)
	// OpenShareLink returns the view cookie, or "" for a link that asks for
	// a password first.
	OpenShareLink(ctx context.Context, slug, token string) (*artifact.ShareLink, string, error)
	UnlockShareLink(ctx context.Context, slug, token, password string) (*artifact.ShareLink, string, error)
}

// Options configures a Gate.
type Options struct {
	// SignInURL is where a browser without access is sent, e.g.
	// https://mcp.art.example.com/oauth/signin.
	SignInURL string
	// SignOutURL is the page that ends a whole sign-in, e.g.
	// https://mcp.art.example.com/oauth/signout.
	SignOutURL string
	// InsecureCookies drops the Secure attribute and the __Host- prefix,
	// for development over plain http.
	InsecureCookies bool
	// Keys authenticates the API key of a request that carries one in
	// Authorization, which then opens a gated page without a sign-in: a
	// read-only key, for tests and screenshots. Nil takes no key. It must
	// be an auth.Recognizer, which tells a key from another bearer token;
	// user.Service is one.
	Keys auth.Authenticator
	// Now is the clock (default time.Now); cookie lifetimes count from it.
	Now func() time.Time
	// Logger receives errors; nil uses slog.Default().
	Logger    *slog.Logger
	Telemetry instrument.Providers
}

// Gate implements site.Gate.
type Gate struct {
	sessions Sessions
	links    Links
	opts     Options
	log      *slog.Logger
	cookies  cookie.Host
	signIn   signin.Client
	keys     auth.PageKeys
	requests metric.Int64Counter
	// results are the counter's attribute sets as the option slices Add
	// takes, built once: every page view passes the gate, and a slice built
	// per call would be allocated each time.
	results map[string][]metric.AddOption
	// guessDelay slows down guesses at a link's password from one address,
	// and linkDelay, which lets many more go first, those from every address
	// together: one visitor's wrong guesses then hold up the link's other
	// visitors only once they are many.
	guessDelay, linkDelay *ratelimit.Backoff
}

// The waits between guesses at a share link's password: a few cost nothing,
// then each failure doubles the wait, up to linkMaxDelay.
const (
	guessFreeFailures = 3
	linkFreeFailures  = 30
	linkBaseDelay     = time.Second
	linkMaxDelay      = time.Minute
)

// Results of the gate, the values of kazari.gate.result.
const (
	resultPublic    = string(views.ViaPublic)
	resultMember    = string(views.ViaMember)
	resultShareLink = string(views.ViaShareLink)
	resultAPIKey    = string(views.ViaKey)
	resultRedirect  = "redirect"
	resultDenied    = "denied"
)

const resultKey = attribute.Key("kazari.gate.result")

const scope = "github.com/PeterBooker/kazari/internal/gate"

//go:embed page.html
var pageHTML string

var pageTmpl = template.Must(theme.Templates().New("page").Parse(pageHTML))

// New returns a Gate.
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
	backoff := func(free int, scope string) *ratelimit.Backoff {
		return ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: free, Base: linkBaseDelay, Max: linkMaxDelay,
			Now: opts.Now, Scope: scope, Telemetry: opts.Telemetry})
	}
	cookies := cookie.Host{Insecure: opts.InsecureCookies}
	return &Gate{sessions: sessions, links: links, opts: opts, log: log, results: results,
		cookies: cookies, keys: auth.NewPageKeys(opts.Telemetry), signIn: signin.Client{SignInURL: opts.SignInURL, Cookies: cookies, NonceCookie: nonceCookie},
		requests: instrument.Handle(opts.Telemetry.Meter(scope).Int64Counter("kazari.gate.requests",
			metric.WithUnit("{request}"), metric.WithDescription("Requests for artifact pages by what the gate decided."))),
		guessDelay: backoff(guessFreeFailures, ratelimit.ScopeIP), linkDelay: backoff(linkFreeFailures, ratelimit.ScopeAccount)}
}

// Allow reports whether r may be served p on host, the artifact host's
// label (<slug> or <slug>--v<N>, either with --review on a review host),
// and who was let in. A public or unlisted artifact is always allowed,
// unless the version is staged or the host is a review host, which never
// answers the public. Otherwise the visitor needs a view cookie that opens
// this host: one from a sign-in, or a share link's, which opens a staged
// version only when the link names it and a review host only with the
// right to comment. A request with a read-only API key is let in too, but
// not on a review host. Without any of these, Allow answers the request
// and returns false: a page navigation is sent to sign in, anything else
// (a script, an image, a fetch, a frame, a client such as curl) gets 401,
// and a request whose key does not open the page is told why.
func (g *Gate) Allow(w http.ResponseWriter, r *http.Request, p *artifact.Published, host string) (views.Access, bool) {
	if !p.Gated() {
		g.decided(r.Context(), resultPublic)
		return views.Access{Via: views.ViaPublic}, true
	}
	a, refusal, err := g.admitted(r, p, host, true)
	if err != nil {
		g.fail(w, r, "check access", "host", host, err)
		return views.Access{}, false
	}
	if a.Via != "" {
		g.decided(r.Context(), string(a.Via))
		return a, true
	}
	// A request that came with a key is a tool's: it is told what is wrong
	// with the key, not sent to sign in.
	if refusal != nil {
		g.decided(r.Context(), resultDenied)
		g.deny(w, r, refusal.status, refusal.text)
		return views.Access{}, false
	}
	if middleware.Navigation(r) {
		g.decided(r.Context(), resultRedirect)
		setNoStore(w.Header())
		g.signIn.Start(w, r, host, r.URL.RequestURI(), nil, http.StatusFound)
		return views.Access{}, false
	}
	g.decided(r.Context(), resultDenied)
	body := "This page is only open to members of this Kazari instance. Open it in a browser to sign in, " +
		"or ask its owner for a share link.\n"
	switch {
	case p.Review:
		body = "This is the review address of a page, where members of this Kazari instance and the people its owner " +
			"sent a link comment on it. Open it in a browser to sign in.\n"
	case p.Staged:
		body = "This version is not published yet, and only members of this Kazari instance can open it. " +
			"Open it in a browser to sign in.\n"
	}
	g.deny(w, r, http.StatusUnauthorized, body)
	return views.Access{}, false
}

// deny answers a request that is not let in with a line of text.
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

// Admits reports whether r's view cookie or key opens host. Unlike Allow it
// answers nothing and counts nothing.
func (g *Gate) Admits(r *http.Request, p *artifact.Published, host string) (bool, error) {
	a, _, err := g.admitted(r, p, host, false)
	return a.Via != "", err
}

// Viewer returns who r's view cookie lets in on host, a zero Access for
// nobody. Like Admits it answers nothing and counts nothing: it is for a
// request the caller answers itself.
func (g *Gate) Viewer(r *http.Request, p *artifact.Published, host string) (views.Access, error) {
	a, _, err := g.admitted(r, p, host, false)
	return a, err
}

// decided counts the gate's decision and puts it on the request's span.
func (g *Gate) decided(ctx context.Context, result string) {
	g.requests.Add(ctx, 1, g.results[result]...)
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(resultKey.String(result))
	}
}

// refusal is the answer to a key that does not open a page.
type refusal struct {
	status int
	text   string
}

// admitted returns how the request opens host: by the key it carries, else
// by its view cookie, a member's sign-in or a share link. It returns a zero
// Access when nothing does, and for a key that does not, why. With count,
// a key's authentication is counted.
func (g *Gate) admitted(r *http.Request, p *artifact.Published, host string, count bool) (views.Access, *refusal, error) {
	// Only a token in the form of a key: any other Authorization is someone
	// else's, such as the token or password of a proxy in front, and the
	// request stands on its cookie as it did before.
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
	a, err := g.byCookie(r, p, host)
	return a, nil, err
}

// byKey lets in the holder of a read-only API key that is not restricted to
// other pages. A tool that drives a browser sends the header to every
// address the page loads from, other sites among them, so a key that could
// change anything is refused here: nobody should come to send one. The
// scopes that count are those the key was issued with, so that a key does
// not open pages while its owner's role is lowered and write again after.
func (g *Gate) byKey(ctx context.Context, token string, p *artifact.Published) (views.Access, *refusal, auth.Principal, error) {
	// A review host is where people write, each under their own name: a
	// key is a tool's, and reads comments through the API.
	if p.Review {
		return views.Access{}, &refusal{http.StatusForbidden,
			"A review address opens in a browser, not for a key. Read the page at its own address, and its comments " +
				"through the API.\n"}, auth.Principal{}, nil
	}
	who, err := g.opts.Keys.Authenticate(ctx, token)
	switch {
	case errors.Is(err, auth.ErrInvalidToken):
		return views.Access{}, &refusal{http.StatusUnauthorized,
			"The key in Authorization is not a valid API key of this Kazari instance: it may have expired or been revoked.\n"}, who, nil
	case err != nil:
		return views.Access{}, nil, who, err
	case who.Source != auth.SourceAPIKey || !slices.Equal(who.KeyScopes, []string{auth.ScopeRead}):
		return views.Access{}, &refusal{http.StatusForbidden,
			"The key in Authorization can do more than read. A page opens only for a key that holds " + auth.ScopeRead +
				" alone, because a browser sends the header to every address the page loads from.\n"}, who, nil
	case !artifact.MatchSlug(who.Slugs, p.Slug):
		return views.Access{}, &refusal{http.StatusForbidden, "The key in Authorization is restricted to other pages.\n"}, who, nil
	}
	return views.Access{Via: views.ViaKey, Handle: who.Handle}, nil, who, nil
}

// byCookie returns how the request's view cookie opens host, by a member's
// sign-in or a share link, or a zero Access when it does not.
func (g *Gate) byCookie(r *http.Request, p *artifact.Published, host string) (views.Access, error) {
	view := g.cookies.Get(r, viewCookie)
	if view == "" {
		return views.Access{}, nil
	}
	if !artifact.IsLinkCookie(view) {
		handle, err := g.sessions.Viewer(r.Context(), host, view)
		switch {
		case errors.Is(err, signin.ErrNotFound):
			return views.Access{}, nil
		case err != nil:
			return views.Access{}, err
		}
		return views.Access{Via: views.ViaMember, Handle: handle}, nil
	}
	l, err := g.links.CheckShareLink(r.Context(), p.Slug, view)
	switch {
	case errors.Is(err, artifact.ErrLinkNotFound):
		return views.Access{}, nil
	case err != nil:
		return views.Access{}, err
	case !linkOpens(l, p):
		return views.Access{}, nil
	}
	return views.Access{Via: views.ViaShareLink, Link: l.Prefix, LinkLabel: l.Label, MayComment: l.MayComment}, nil
}

// linkOpens reports whether share link l opens p where it is being served.
// A link is for the people a page is published to, so it opens a staged
// version only when it names that version, and a review host only when it
// carries the right to comment.
func linkOpens(l *artifact.ShareLink, p *artifact.Published) bool {
	if p.Staged && l.Version != p.VersionNumber {
		return false
	}
	return !p.Review || l.MayComment
}

// ServeReserved answers a request under Prefix on host, for artifact p.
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

// method answers 405 unless r uses one of allowed. HEAD is not implied:
// these paths change state, and a link scanner's HEAD must not.
func (g *Gate) method(w http.ResponseWriter, r *http.Request, allowed ...string) bool {
	if slices.Contains(allowed, r.Method) {
		return true
	}
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	g.page(w, r, http.StatusMethodNotAllowed, page{Title: "Method not allowed", Message: "This address only opens in a browser."})
	return false
}

// callback redeems the code a sign-in sent back, sets the view cookie and
// returns to the page the visitor wanted. The nonce cookie stays until it
// expires: another tab's sign-in may still be on its way back with it.
func (g *Gate) callback(w http.ResponseWriter, r *http.Request, host string) {
	v, err := g.sessions.Redeem(r.Context(), r.URL.Query().Get("code"), host, g.signIn.Nonce(r))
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
	// Location is set as is: http.Redirect would clean the path, and
	// cleaning can turn a path on this host into one a browser reads as
	// another host's.
	setNoStore(w.Header())
	w.Header().Set("Location", signin.ReturnPath(v.Path))
	w.WriteHeader(http.StatusFound)
}

// share opens a share link: the view cookie it gives lasts until the link
// expires, and the browser goes on to the page without the token in its
// address bar or history. A link with a password moves its token to a
// short-lived cookie instead and comes back here without it, to a form that
// posts the password.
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
	if !g.linkFits(w, r, p, token) {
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
		g.page(w, r, http.StatusOK, passwordPage(""))
	}
}

// unlock checks the password posted for the link whose token the share
// cookie holds, as slowly as the guesses before it make it wait.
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
		g.page(w, r, http.StatusForbidden, page{Title: "Form expired",
			Message: "This password form has expired. Open the link you were sent again."})
		return
	}
	if !g.linkFits(w, r, p, token) {
		g.cookies.Delete(w, shareCookie)
		return
	}
	if password == "" {
		g.page(w, r, http.StatusBadRequest, passwordPage("Enter the password."))
		return
	}
	link := p.Slug + " " + strings.SplitN(token, "_", 3)[1]
	guess := link + " " + ratelimit.IPKey(r)
	attempt, wait := ratelimit.BeginPair(r.Context(), g.guessDelay, guess, g.linkDelay, link)
	if wait > 0 {
		w.Header().Set("Retry-After", ratelimit.RetryAfter(wait))
		g.page(w, r, http.StatusTooManyRequests, passwordPage("Too many tries. Try again in "+ratelimit.WaitText(wait)+"."))
		return
	}
	l, cookie, err := g.links.UnlockShareLink(r.Context(), p.Slug, token, password)
	switch {
	case errors.Is(err, artifact.ErrForbidden):
		attempt.Failed()
		g.page(w, r, http.StatusForbidden, passwordPage("That password is not right."))
	case errors.Is(err, user.ErrBusy):
		attempt.Done()
		w.Header().Set("Retry-After", "5")
		g.page(w, r, http.StatusServiceUnavailable, passwordPage("The server is busy. Try again in a moment."))
	case errors.Is(err, context.Canceled):
		attempt.Done() // the visitor left; there is no one to answer
	case err != nil:
		attempt.Done()
		g.cookies.Delete(w, shareCookie)
		g.linkFailed(w, r, p, err)
	default:
		attempt.Done()
		g.guessDelay.Reset(guess)
		g.linkDelay.Reset(link)
		g.cookies.Delete(w, shareCookie)
		g.opened(w, l, cookie)
	}
}

// linkFits reports whether the share link with token opens p on this host.
// When it does not, linkFits has answered: a link that is none as
// linkFailed does, and a working one with what it does open.
func (g *Gate) linkFits(w http.ResponseWriter, r *http.Request, p *artifact.Published, token string) bool {
	l, err := g.links.FindShareLink(r.Context(), p.Slug, token)
	if err != nil {
		g.linkFailed(w, r, p, err)
		return false
	}
	if linkOpens(l, p) {
		return true
	}
	if p.Staged && l.Version != p.VersionNumber {
		g.page(w, r, http.StatusForbidden, page{Title: "Not published yet",
			Message: "This version of the page is not published yet, and this share link was not made for it.",
			Link:    "/", LinkText: "Sign in to open it"})
		return false
	}
	g.page(w, r, http.StatusForbidden, page{Title: "Not a link for comments",
		Message: "This is the address where a page is commented on, and this share link opens the page only. " +
			"Ask the person who sent it for a link to comment with.",
		Link: "/", LinkText: "Sign in to open it"})
	return false
}

// maxUnlockBytes bounds the password form: a password of at most
// artifact.ShareLinkPasswordMax four-byte characters, encoded.
const maxUnlockBytes = 16 << 10

// opened sets the view cookie of an opened link and goes on to the page.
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

// passwordPage asks for the password of the link whose token the share
// cookie holds.
func passwordPage(problem string) page {
	return page{Title: "Enter the password",
		Message: "This page needs the password that came with its link.",
		Unlock:  &unlockForm{Action: SharePath, Error: problem}}
}

// signOut shows a button (GET) or leaves this host (POST): its view session
// ends and its cookie is dropped, a share link's too. That is all an
// artifact host can do. Script on this host passes the same-origin check
// and could read a token from the form, so nothing here can tell a person
// from the page, and a sign-in ends only on the MCP host's page, which
// every answer links to. A sign-in that goes on opens this host again with
// no prompt, so the pages say so.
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

// fail logs an error that is not the visitor's doing, with the key and
// value that say where, and answers with a page that says nothing about it.
func (g *Gate) fail(w http.ResponseWriter, r *http.Request, what, key, value string, err error) {
	g.log.ErrorContext(r.Context(), "gate: "+what, key, value, "err", err)
	g.page(w, r, http.StatusInternalServerError, page{Title: "Something went wrong", Message: "Please try again later."})
}

// page is the data of the instance page shown on an artifact host.
type page struct {
	Title, Message string
	Link, LinkText string      // an optional link under the message
	Form           string      // the action of a sign-out button, if any
	Unlock         *unlockForm // the password form of a share link, if any
}

// unlockForm asks for a share link's password.
type unlockForm struct {
	Action string
	Error  string // why the last try failed, if it did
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

// setNoStore marks a gate response as never cached and never sending a
// referrer: redirects and pages here carry codes and tokens in their URLs.
func setNoStore(h http.Header) {
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
}
