package gate_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/signin"
)

var now = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

const (
	signInURL   = "https://mcp.art.test/oauth/signin"
	signOutURL  = "https://mcp.art.test/oauth/signout"
	viewToken   = "view-token-of-alice-on-team"
	stagedToken = "view-token-of-alice-on-team--v2"
)

var linkToken = artifact.LinkTokenPrefix + "aaaaaaaa_" + strings.Repeat("b", 52)

type fakeSessions struct {
	mu       sync.Mutex
	redeemed []string // code host nonce
	ended    []string // host token
	err      error    // returned by every call when set
	// byKey and keyScopes describe the API key alice signed in with.
	byKey     bool
	keyScopes []string
	admin     bool // alice is an admin
}

func (f *fakeSessions) Redeem(_ context.Context, code, host, nonce string) (signin.View, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redeemed = append(f.redeemed, code+" "+host+" "+nonce)
	if f.err != nil {
		return signin.View{}, f.err
	}
	// As signin.Service: a missing nonce never matches.
	if nonce == "" {
		return signin.View{}, signin.ErrNotFound
	}
	switch code {
	case "good":
		return signin.View{Token: viewToken, ExpiresAt: now.Add(12 * time.Hour), Path: "/report?q=1"}, nil
	case "sneaky":
		return signin.View{Token: viewToken, ExpiresAt: now.Add(time.Hour), Path: "//evil.example/"}, nil
	case "dotted":
		return signin.View{Token: viewToken, ExpiresAt: now.Add(time.Hour), Path: `/x/../\evil.example/`}, nil
	case "dots":
		return signin.View{Token: viewToken, ExpiresAt: now.Add(time.Hour), Path: "/a/../b?c=1"}, nil
	}
	return signin.View{}, signin.ErrNotFound
}

func (f *fakeSessions) Reader(_ context.Context, host, token string) (signin.Reader, error) {
	if f.err != nil {
		return signin.Reader{}, f.err
	}
	if token == map[string]string{"team": viewToken, "team--v2": stagedToken}[host] {
		return signin.Reader{Handle: "alice", Admin: f.admin, ByKey: f.byKey, KeyScopes: f.keyScopes}, nil
	}
	return signin.Reader{}, signin.ErrNotFound
}

func (f *fakeSessions) EndView(_ context.Context, host, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended = append(f.ended, host+" "+token)
	return f.err
}

type fakeLinks struct {
	mu       sync.Mutex
	opened   int
	unlocked []string // the passwords UnlockShareLink was given
	gone     bool     // the link was revoked
	err      error    // returned by UnlockShareLink when set
	// comment gives both links the right to comment, and version is the
	// version they name.
	comment bool
	version int
	// lockedTTL is the time left on lockedToken's link, 24 hours when zero.
	lockedTTL time.Duration
}

func (f *fakeLinks) link(prefix string, ttl time.Duration, password bool) *artifact.ShareLink {
	return &artifact.ShareLink{Prefix: prefix, Label: "Acme", ExpiresAt: now.Add(ttl), HasPassword: password,
		MayComment: f.comment, Version: f.version}
}

func (f *fakeLinks) locked() *artifact.ShareLink {
	return f.link("pppppppp", cmp.Or(f.lockedTTL, 24*time.Hour), true)
}

func (f *fakeLinks) FindShareLink(_ context.Context, slug, token string) (*artifact.ShareLink, error) {
	switch {
	case slug != "team" || f.gone:
	case token == linkToken:
		return f.link("aaaaaaaa", 48*time.Hour, false), nil
	case token == lockedToken:
		return f.locked(), nil
	}
	return nil, artifact.ErrLinkNotFound
}

// lockedToken is a second link of team's, which asks for lockedPassword;
// its view cookie is lockedCookie.
var (
	lockedToken  = artifact.LinkTokenPrefix + "pppppppp_" + strings.Repeat("q", 52)
	lockedCookie = lockedToken + ".proof"
)

const lockedPassword = "open sesame please"

func (f *fakeLinks) CheckShareLink(_ context.Context, slug, cookie string) (*artifact.ShareLink, error) {
	if slug != "team" || f.gone || (cookie != linkToken && cookie != lockedCookie) {
		return nil, artifact.ErrLinkNotFound
	}
	if cookie == lockedCookie {
		return f.locked(), nil
	}
	return f.link("aaaaaaaa", 48*time.Hour, false), nil
}

func (f *fakeLinks) OpenShareLink(ctx context.Context, slug, token string) (*artifact.ShareLink, string, error) {
	if slug == "team" && token == lockedToken && !f.gone {
		return f.locked(), "", nil
	}
	l, err := f.CheckShareLink(ctx, slug, token)
	if err != nil {
		return nil, "", err
	}
	f.mu.Lock()
	f.opened++
	f.mu.Unlock()
	return l, token, nil
}

func (f *fakeLinks) UnlockShareLink(_ context.Context, slug, token, password string) (*artifact.ShareLink, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unlocked = append(f.unlocked, password)
	if f.err != nil {
		return nil, "", f.err
	}
	if slug != "team" || token != lockedToken || f.gone {
		return nil, "", artifact.ErrLinkNotFound
	}
	if password != lockedPassword {
		return nil, "", artifact.ErrForbidden
	}
	f.opened++
	return f.locked(), lockedCookie, nil
}

type fixture struct {
	g        *gate.Gate
	sessions *fakeSessions
	links    *fakeLinks
}

func newFixture() *fixture {
	fx := &fixture{sessions: &fakeSessions{}, links: &fakeLinks{}}
	fx.g = gate.New(fx.sessions, fx.links, gate.Options{SignInURL: signInURL, SignOutURL: signOutURL, Now: func() time.Time { return now }})
	return fx
}

var (
	team   = &artifact.Published{Slug: "team", VersionID: 1, VersionNumber: 1, Visibility: artifact.Members}
	public = &artifact.Published{Slug: "demo", VersionID: 2, VersionNumber: 1, Visibility: artifact.Public}
)

var navigate = http.Header{"Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}

func request(method, target string, header http.Header, cookies ...*http.Cookie) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Host = "team.art.test"
	maps.Copy(r.Header, header)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	return r
}

func (fx *fixture) allow(r *http.Request, p *artifact.Published, host string) (bool, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	_, ok := fx.g.Allow(rec, r, p, host)
	return ok, rec
}

func cookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func s256(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestAllowPublic(t *testing.T) {
	fx := newFixture()
	ok, rec := fx.allow(request(http.MethodGet, "/", navigate), public, "demo")
	if !ok || rec.Code != http.StatusOK || rec.Body.Len() != 0 || len(rec.Header()) != 0 {
		t.Fatalf("public artifact: ok %v, status %d, headers %v", ok, rec.Code, rec.Header())
	}
}

func TestAllowSendsNavigationsToSignIn(t *testing.T) {
	fx := newFixture()
	ok, rec := fx.allow(request(http.MethodGet, "/report?q=1", navigate), team, "team--v2")
	if ok || rec.Code != http.StatusFound {
		t.Fatalf("ok %v, status %d", ok, rec.Code)
	}
	nonce := cookie(rec, "__Host-kazari_nonce")
	if nonce == nil || !nonce.HttpOnly || !nonce.Secure || nonce.Path != "/" || nonce.Domain != "" ||
		nonce.SameSite != http.SameSiteLaxMode || nonce.MaxAge != 600 || len(nonce.Value) != 43 {
		t.Fatalf("nonce cookie = %+v", nonce)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := loc.Query()
	if loc.Scheme+"://"+loc.Host+loc.Path != signInURL || q.Get("host") != "team--v2" || q.Get("path") != "/report?q=1" ||
		q.Get("nonce") != s256(nonce.Value) {
		t.Fatalf("Location = %s (nonce %s)", loc, nonce.Value)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", got)
	}

	// A second tab reuses the browser's nonce, so both sign-ins complete.
	_, rec2 := fx.allow(request(http.MethodGet, "/", navigate, nonce), team, "team")
	if c := cookie(rec2, "__Host-kazari_nonce"); c == nil || c.Value != nonce.Value {
		t.Fatalf("second redirect set nonce %+v, want %q again", c, nonce.Value)
	}
}

// A page load another host started with no click gets a page on this host that links on
// to sign in, not a redirect; one after a click, or from this host or the address bar,
// is redirected.
func TestAllowShowsUnpromptedNavigationsAPage(t *testing.T) {
	fx := newFixture()
	for _, tc := range []struct {
		name     string
		header   http.Header
		redirect bool
	}{
		{"a form another site submitted", http.Header{"Sec-Fetch-Site": {"cross-site"}}, false},
		{"a sibling host's script", http.Header{"Sec-Fetch-Site": {"same-site"}}, false},
		{"a click on another site", http.Header{"Sec-Fetch-Site": {"cross-site"}, "Sec-Fetch-User": {"?1"}}, true},
		{"a click on a sibling host", http.Header{"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-User": {"?1"}}, true},
		{"this host's own link", http.Header{"Sec-Fetch-Site": {"same-origin"}}, true},
		{"a typed address", http.Header{"Sec-Fetch-Site": {"none"}}, true},
	} {
		header := tc.header.Clone()
		maps.Copy(header, navigate)
		ok, rec := fx.allow(request(http.MethodGet, "/report?q=1", header), team, "team")
		if ok {
			t.Errorf("Allow(%s) let the request in", tc.name)
			continue
		}
		if tc.redirect {
			if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), signInURL+"?") {
				t.Errorf("Allow(%s) = %d, Location %q, want a redirect to sign in", tc.name, rec.Code, rec.Header().Get("Location"))
			}
			continue
		}
		body := rec.Body.String()
		if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || !strings.Contains(body, `<a href="/report?q=1">Sign in</a>`) {
			t.Errorf("Allow(%s) = %d, Location %q, body %q, want a page that links to /report?q=1", tc.name, rec.Code, rec.Header().Get("Location"), body)
		}
		if c := cookie(rec, "__Host-kazari_nonce"); c != nil {
			t.Errorf("Allow(%s) set a nonce cookie %+v, want none", tc.name, c)
		}
		for k, want := range map[string]string{"Cache-Control": "no-store", "X-Frame-Options": "DENY", "Content-Type": "text/html; charset=utf-8"} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("Allow(%s): %s = %q, want %q", tc.name, k, got, want)
			}
		}
	}

	// The link stays on this host whatever the path.
	header := http.Header{"Sec-Fetch-Site": {"cross-site"}}
	maps.Copy(header, navigate)
	_, rec := fx.allow(request(http.MethodGet, "//evil.example/x", header), team, "team")
	if body := rec.Body.String(); !strings.Contains(body, `<a href="/">Sign in</a>`) {
		t.Errorf("Allow(//evil.example/x from another site) = %d %q, want a link to /", rec.Code, body)
	}
}

func TestAllowAnswersOtherRequests401(t *testing.T) {
	fx := newFixture()
	for name, tc := range map[string]struct {
		method string
		header http.Header
		status int
	}{
		"script":                   {http.MethodGet, http.Header{"Sec-Fetch-Mode": {"no-cors"}, "Sec-Fetch-Dest": {"script"}}, http.StatusUnauthorized},
		"fetch":                    {http.MethodGet, http.Header{"Sec-Fetch-Mode": {"cors"}, "Sec-Fetch-Dest": {"empty"}}, http.StatusUnauthorized},
		"frame":                    {http.MethodGet, http.Header{"Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"iframe"}}, http.StatusUnauthorized},
		"curl":                     {http.MethodGet, http.Header{"Accept": {"*/*"}}, http.StatusUnauthorized},
		"head":                     {http.MethodHead, navigate, http.StatusUnauthorized},
		"browser without metadata": {http.MethodGet, http.Header{"Accept": {"text/html,application/xhtml+xml"}}, http.StatusFound},
	} {
		ok, rec := fx.allow(request(tc.method, "/app.js", tc.header), team, "team")
		if ok || rec.Code != tc.status {
			t.Errorf("%s: ok %v, status %d, want %d", name, ok, rec.Code, tc.status)
		}
		if tc.status == http.StatusUnauthorized {
			if cookie(rec, "__Host-kazari_nonce") != nil {
				t.Errorf("%s: a 401 set a nonce cookie", name)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("%s: Cache-Control = %q", name, got)
			}
		}
	}
}

func TestAllowWithCookies(t *testing.T) {
	fx := newFixture()
	view := &http.Cookie{Name: "__Host-kazari_view", Value: viewToken}
	if ok, rec := fx.allow(request(http.MethodGet, "/", nil, view), team, "team"); !ok || rec.Code != http.StatusOK {
		t.Fatalf("view session: ok %v, status %d", ok, rec.Code)
	}
	// The view session is for "team" only, not its version hosts.
	if ok, _ := fx.allow(request(http.MethodGet, "/", nil, view), team, "team--v1"); ok {
		t.Fatal("team's view session opened team--v1")
	}
	// A plain name, as a sibling artifact could set with Domain=<base>,
	// is ignored.
	if ok, _ := fx.allow(request(http.MethodGet, "/", nil, &http.Cookie{Name: "kazari_view", Value: viewToken}), team, "team"); ok {
		t.Fatal("a cookie without the __Host- prefix was accepted")
	}

	link := &http.Cookie{Name: "__Host-kazari_view", Value: linkToken}
	for _, host := range []string{"team", "team--v1"} {
		if ok, _ := fx.allow(request(http.MethodGet, "/", nil, link), team, host); !ok {
			t.Fatalf("share link refused on %s", host)
		}
	}
	other := &artifact.Published{Slug: "other", VersionID: 9, VersionNumber: 1, Visibility: artifact.Members}
	if ok, _ := fx.allow(request(http.MethodGet, "/", nil, link), other, "other"); ok {
		t.Fatal("team's share link opened another artifact")
	}
	fx.links.gone = true
	if ok, rec := fx.allow(request(http.MethodGet, "/", navigate, link), team, "team"); ok || rec.Code != http.StatusFound {
		t.Fatalf("revoked link: ok %v, status %d", ok, rec.Code)
	}

	fx.sessions.err = errors.New("database down")
	if ok, rec := fx.allow(request(http.MethodGet, "/", nil, view), team, "team"); ok || rec.Code != http.StatusInternalServerError {
		t.Fatalf("store failure: ok %v, status %d", ok, rec.Code)
	}
}

func TestAllowSaysWhoWasLetIn(t *testing.T) {
	fx := newFixture()
	tests := []struct {
		name   string
		p      *artifact.Published
		cookie *http.Cookie
		want   gate.Access
		ok     bool
	}{
		{"public", public, nil, gate.Access{Via: gate.ViaPublic}, true},
		{"member", team, &http.Cookie{Name: "__Host-kazari_view", Value: viewToken}, gate.Access{Via: gate.ViaMember, Handle: "alice"}, true},
		{"share link", team, &http.Cookie{Name: "__Host-kazari_view", Value: linkToken}, gate.Access{Via: gate.ViaShareLink, Link: "aaaaaaaa", LinkLabel: "Acme"}, true},
		{"nobody", team, nil, gate.Access{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cookies []*http.Cookie
			if tt.cookie != nil {
				cookies = append(cookies, tt.cookie)
			}
			got, ok := fx.g.Allow(httptest.NewRecorder(), request(http.MethodGet, "/", nil, cookies...), tt.p, tt.p.Slug)
			if got != tt.want || ok != tt.ok {
				t.Errorf("Allow(%s) = %+v, %v; want %+v, %v", tt.name, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func (fx *fixture) reserved(r *http.Request, p *artifact.Published, host string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	fx.g.ServeReserved(rec, r, p, host)
	return rec
}

func TestCallback(t *testing.T) {
	fx := newFixture()
	nonce := &http.Cookie{Name: "__Host-kazari_nonce", Value: strings.Repeat("n", 43)}
	rec := fx.reserved(request(http.MethodGet, gate.CallbackPath+"?code=good", navigate, nonce), team, "team")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/report?q=1" {
		t.Fatalf("status %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := fx.sessions.redeemed; len(got) != 1 || got[0] != "good team "+nonce.Value {
		t.Fatalf("Redeem calls = %q", got)
	}
	view := cookie(rec, "__Host-kazari_view")
	if view == nil || view.Value != viewToken || !view.HttpOnly || !view.Secure || view.Path != "/" ||
		view.SameSite != http.SameSiteLaxMode || view.MaxAge != int((12*time.Hour)/time.Second) {
		t.Fatalf("view cookie = %+v", view)
	}
	// The nonce stays: another tab's sign-in may come back with it.
	if c := cookie(rec, "__Host-kazari_nonce"); c != nil {
		t.Fatalf("the callback touched the nonce cookie: %+v", c)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}

	// The return path never leaves the host, and is sent as it is, not
	// cleaned into a form a browser reads as another host.
	for code, want := range map[string]string{"sneaky": "/", "dotted": "/", "dots": "/a/../b?c=1"} {
		rec = fx.reserved(request(http.MethodGet, gate.CallbackPath+"?code="+code, navigate, nonce), team, "team")
		if got := rec.Header().Get("Location"); rec.Code != http.StatusFound || got != want {
			t.Fatalf("%s: status %d, Location %q, want %q", code, rec.Code, got, want)
		}
	}

	rec = fx.reserved(request(http.MethodGet, gate.CallbackPath+"?code=bad", navigate, nonce), team, "team")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Sign-in failed") || cookie(rec, "__Host-kazari_view") != nil {
		t.Fatalf("bad code: status %d, body %q", rec.Code, rec.Body.String())
	}
	// The nonce cookie has expired, or the sign-in began in another browser.
	rec = fx.reserved(request(http.MethodGet, gate.CallbackPath+"?code=good", navigate), team, "team")
	if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, "Sign-in took too long") ||
		!strings.Contains(body, "within 10 minutes of opening the sign-in page, in the same browser, with cookies allowed for this site.") || !strings.Contains(body, `<a href="/">Open the page again</a>`) ||
		cookie(rec, "__Host-kazari_view") != nil {
		t.Fatalf("a code without the nonce: status %d, want 400 saying the sign-in took too long: %q", rec.Code, body)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("page CSP = %q", csp)
	}
}

func TestShare(t *testing.T) {
	fx := newFixture()
	rec := fx.reserved(request(http.MethodGet, gate.SharePath+"?token="+linkToken, navigate), team, "team--v1")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("status %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	view := cookie(rec, "__Host-kazari_view")
	if view == nil || view.Value != linkToken || !view.HttpOnly || view.MaxAge != int((48*time.Hour)/time.Second) {
		t.Fatalf("view cookie = %+v", view)
	}
	if fx.links.opened != 1 {
		t.Fatalf("opened %d times", fx.links.opened)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", got)
	}

	// A HEAD, as link scanners send, neither counts nor sets anything.
	rec = fx.reserved(request(http.MethodHead, gate.SharePath+"?token="+linkToken, nil), team, "team")
	if rec.Code != http.StatusMethodNotAllowed || fx.links.opened != 1 || cookie(rec, "__Host-kazari_view") != nil {
		t.Fatalf("HEAD: status %d, opened %d", rec.Code, fx.links.opened)
	}

	rec = fx.reserved(request(http.MethodGet, gate.SharePath+"?token="+linkToken, navigate), public, "demo")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Link not valid") {
		t.Fatalf("another artifact's link: status %d, body %q", rec.Code, rec.Body.String())
	}
}

// A staged version opens for a member's sign-in, whatever the page's
// visibility, and never for a share link, which is for the published page.
func TestStagedVersion(t *testing.T) {
	fx := newFixture()
	staged := &artifact.Published{Slug: "team", VersionID: 3, VersionNumber: 2, Visibility: artifact.Public, Staged: true}

	ok, rec := fx.allow(request(http.MethodGet, "/", navigate), staged, "team--v2")
	if ok || rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), signInURL+"?") {
		t.Errorf("staged, no cookie, navigation: ok %v, status %d, Location %q; want a redirect to sign in",
			ok, rec.Code, rec.Header().Get("Location"))
	}
	ok, rec = fx.allow(request(http.MethodGet, "/app.js", nil), staged, "team--v2")
	if ok || rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "not published yet") {
		t.Errorf("staged, no cookie, fetch: ok %v, status %d, body %q; want 401 saying it is not published yet",
			ok, rec.Code, rec.Body.String())
	}

	link := &http.Cookie{Name: "__Host-kazari_view", Value: linkToken}
	if ok, _ := fx.allow(request(http.MethodGet, "/", nil, link), staged, "team--v2"); ok {
		t.Error("a share link opened a staged version")
	}
	view := &http.Cookie{Name: "__Host-kazari_view", Value: stagedToken}
	a, ok := fx.g.Allow(httptest.NewRecorder(), request(http.MethodGet, "/", nil, view), staged, "team--v2")
	if !ok || a.Via != gate.ViaMember || a.Handle != "alice" {
		t.Errorf("staged, member's view session: ok %v, access %+v; want alice as a member", ok, a)
	}

	rec = fx.reserved(request(http.MethodGet, gate.SharePath+"?token="+linkToken, navigate), staged, "team--v2")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Not published yet") ||
		cookie(rec, "__Host-kazari_view") != nil || fx.links.opened != 0 {
		t.Errorf("share path on a staged version: status %d, opened %d, body %q; want 403, no cookie, not counted",
			rec.Code, fx.links.opened, rec.Body.String())
	}
}

// A link that names a version opens it staged, on its version host.
func TestStagedVersionWithItsLink(t *testing.T) {
	staged := &artifact.Published{Slug: "team", Visibility: artifact.Public, VersionNumber: 2, Staged: true}
	link := &http.Cookie{Name: "__Host-kazari_view", Value: linkToken}
	for _, tt := range []struct {
		name    string
		version int
		want    bool
	}{{"the version it names", 2, true}, {"another version", 3, false}, {"no version", 0, false}} {
		fx := newFixture()
		fx.links.version = tt.version
		if ok, _ := fx.allow(request(http.MethodGet, "/", nil, link), staged, "team--v2"); ok != tt.want {
			t.Errorf("a link for %s on the staged version 2: let in %v, want %v", tt.name, ok, tt.want)
		}
		rec := fx.reserved(request(http.MethodGet, gate.SharePath+"?token="+linkToken, navigate), staged, "team--v2")
		if opened := rec.Code == http.StatusFound && cookie(rec, "__Host-kazari_view") != nil; opened != tt.want || (fx.links.opened == 1) != tt.want {
			t.Errorf("opening a link for %s on the staged version 2: status %d, counted %d; want opened %v", tt.name, rec.Code, fx.links.opened, tt.want)
		}
	}
}

// Review is the page's own business: the gate says only whether a share link carries the right to comment.
func TestPageUnderReview(t *testing.T) {
	review := func(p artifact.Published) *artifact.Published {
		p.Review = true
		return &p
	}
	open := review(artifact.Published{Slug: "team", Visibility: artifact.Public, VersionNumber: 1})
	members := review(artifact.Published{Slug: "team", Visibility: artifact.Members, VersionNumber: 1})
	staged := review(artifact.Published{Slug: "team", Visibility: artifact.Public, VersionNumber: 2, Staged: true})
	link := &http.Cookie{Name: "__Host-kazari_view", Value: linkToken}

	t.Run("nobody", func(t *testing.T) {
		fx := newFixture()
		rec := httptest.NewRecorder()
		a, ok := fx.g.Allow(rec, request(http.MethodGet, "/", navigate), open, "team")
		if want := (gate.Access{Via: gate.ViaPublic}); !ok || a != want || rec.Code != http.StatusOK || len(rec.Header()) != 0 {
			t.Errorf("no cookie, a public page under review: %+v, %v, status %d, headers %v; want %+v let in and nothing written",
				a, ok, rec.Code, rec.Header(), want)
		}

		for _, tt := range []struct {
			p    *artifact.Published
			host string
		}{{members, "team"}, {staged, "team--v2"}} {
			ok, rec := fx.allow(request(http.MethodGet, "/", navigate), tt.p, tt.host)
			if ok || rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), signInURL+"?") {
				t.Errorf("no cookie, navigation to %s under review: let in %v, status %d; want a redirect to sign in", tt.host, ok, rec.Code)
			}
			if host := queryOf(t, rec.Header().Get("Location")).Get("host"); host != tt.host {
				t.Errorf("the sign-in for %s under review is for the host %q, want the page's own", tt.host, host)
			}
		}
		ok, rec = fx.allow(request(http.MethodGet, "/app.js", nil), members, "team")
		if ok || rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "only open to members") ||
			strings.Contains(rec.Body.String(), "review") {
			t.Errorf("no cookie, fetch from a members page under review: let in %v, status %d, body %q; want the 401 of any members page",
				ok, rec.Code, rec.Body.String())
		}
	})

	t.Run("member", func(t *testing.T) {
		fx := newFixture()
		view := &http.Cookie{Name: "__Host-kazari_view", Value: viewToken}
		a, ok := fx.g.Allow(httptest.NewRecorder(), request(http.MethodGet, "/", nil, view), members, "team")
		if want := (gate.Access{Via: gate.ViaMember, Handle: "alice"}); !ok || a != want {
			t.Errorf("a member's view session on a members page under review: %+v, %v; want %+v", a, ok, want)
		}
		a, ok = fx.g.Allow(httptest.NewRecorder(), request(http.MethodGet, "/", nil, &http.Cookie{Name: "__Host-kazari_view", Value: stagedToken}), staged, "team--v2")
		if want := (gate.Access{Via: gate.ViaMember, Handle: "alice"}); !ok || a != want {
			t.Errorf("a member's view session on a staged version under review: %+v, %v; want %+v", a, ok, want)
		}
	})

	t.Run("a link with the right to comment", func(t *testing.T) {
		fx := newFixture()
		fx.links.comment = true
		a, ok := fx.g.Allow(httptest.NewRecorder(), request(http.MethodGet, "/", nil, link), members, "team")
		want := gate.Access{Via: gate.ViaShareLink, Link: "aaaaaaaa", LinkLabel: "Acme", MayComment: true}
		if !ok || a != want {
			t.Errorf("a comment link on a members page under review: %+v, %v; want %+v", a, ok, want)
		}
		rec := fx.reserved(request(http.MethodGet, gate.SharePath+"?token="+linkToken, navigate), members, "team")
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" || cookie(rec, "__Host-kazari_view") == nil {
			t.Errorf("opening a comment link on the page's own host: status %d, Location %q; want the view cookie and a redirect to /",
				rec.Code, rec.Header().Get("Location"))
		}
		if ok, _ := fx.allow(request(http.MethodGet, "/", nil, link), staged, "team--v2"); ok {
			t.Error("a comment link that names no version opened a staged one")
		}
		fx.links.version = 2
		a, ok = fx.g.Allow(httptest.NewRecorder(), request(http.MethodGet, "/", nil, link), staged, "team--v2")
		if !ok || a != want {
			t.Errorf("a comment link that names the staged version, on its host: %+v, %v; want %+v", a, ok, want)
		}
	})

	t.Run("a link without the right", func(t *testing.T) {
		fx := newFixture()
		a, ok := fx.g.Allow(httptest.NewRecorder(), request(http.MethodGet, "/", nil, link), members, "team")
		want := gate.Access{Via: gate.ViaShareLink, Link: "aaaaaaaa", LinkLabel: "Acme"}
		if !ok || a != want {
			t.Errorf("a share link without the right to comment on a members page under review: %+v, %v; want %+v", a, ok, want)
		}
		if admits, err := fx.g.Admits(request(http.MethodGet, "/sw.js", nil, link), members, "team"); err != nil || !admits {
			t.Errorf("Admits with a share link without the right to comment = %v, %v; want true", admits, err)
		}
		rec := fx.reserved(request(http.MethodGet, gate.SharePath+"?token="+linkToken, navigate), members, "team")
		view := cookie(rec, "__Host-kazari_view")
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" || view == nil || view.Value != linkToken || fx.links.opened != 1 {
			t.Errorf("opening it: status %d, Location %q, view cookie %v, counted %d; want a redirect to / with the cookie, counted once",
				rec.Code, rec.Header().Get("Location"), view, fx.links.opened)
		}
		rec = fx.reserved(request(http.MethodGet, gate.SharePath+"?token="+lockedToken, navigate), members, "team")
		if share := cookie(rec, "__Host-kazari_share"); rec.Code != http.StatusSeeOther || share == nil || share.Value != lockedToken {
			t.Errorf("opening one with a password: status %d, share cookie %v; want 303 to the password form with the token in the cookie", rec.Code, share)
		}
		rec = fx.reserved(request(http.MethodGet, gate.SharePath+"?token=kzs_nope", navigate), members, "team")
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Link not valid") {
			t.Errorf("opening a link that is none: status %d, want 403 Link not valid", rec.Code)
		}
	})
}

func TestSignIn(t *testing.T) {
	for _, tt := range []struct {
		name, path, want string
	}{
		{"a path with a query", "/report?q=1", "/report?q=1"},
		{"the root", "/", "/"},
		{"no path", "", "/"},
		{"a path without its slash", "report", "/"},
		{"a path on another host", "//evil.example/x", "/"},
		{"another host behind a backslash", `/\evil.example/x`, "/"},
		{"a backslash further in", `/x/../\evil.example/`, "/"},
		{"a URL", "https://evil.example/x", "/"},
		{"a control character", "/x\r\nSet-Cookie: a=b", "/"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture()
			rec := httptest.NewRecorder()
			fx.g.SignIn(rec, request(http.MethodGet, "/.kazari/review/signin", navigate), "demo", tt.path)
			loc, err := url.Parse(rec.Header().Get("Location"))
			if err != nil {
				t.Fatalf("SignIn(demo, %q): Location %q: %v", tt.path, rec.Header().Get("Location"), err)
			}
			if got := loc.Scheme + "://" + loc.Host + loc.Path; rec.Code != http.StatusFound || got != signInURL {
				t.Errorf("SignIn(demo, %q): status %d to %q, want 302 to %s", tt.path, rec.Code, got, signInURL)
			}
			nonce := cookie(rec, "__Host-kazari_nonce")
			if nonce == nil || len(nonce.Value) != 43 || !nonce.HttpOnly || !nonce.Secure {
				t.Fatalf("SignIn(demo, %q) set the nonce cookie %+v, want one of 43 characters, HttpOnly and Secure", tt.path, nonce)
			}
			q := loc.Query()
			if q.Get("host") != "demo" || q.Get("path") != tt.want || q.Get("nonce") != s256(nonce.Value) {
				t.Errorf("SignIn(demo, %q) asks for host %q, path %q, nonce %q; want demo, %q and the hash of the cookie",
					tt.path, q.Get("host"), q.Get("path"), q.Get("nonce"), tt.want)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("SignIn(demo, %q): Cache-Control = %q, want no-store", tt.path, got)
			}
			if cookie(rec, "__Host-kazari_view") != nil {
				t.Errorf("SignIn(demo, %q) set a view cookie", tt.path)
			}
		})
	}

	// A browser that is signing in on another tab keeps its nonce.
	fx := newFixture()
	first := httptest.NewRecorder()
	fx.g.SignIn(first, request(http.MethodGet, "/.kazari/review/signin", navigate), "demo", "/")
	nonce := cookie(first, "__Host-kazari_nonce")
	if nonce == nil {
		t.Fatal("SignIn set no nonce cookie")
	}
	second := httptest.NewRecorder()
	fx.g.SignIn(second, request(http.MethodGet, "/.kazari/review/signin", navigate, nonce), "demo", "/a")
	if c := cookie(second, "__Host-kazari_nonce"); c == nil || c.Value != nonce.Value {
		t.Errorf("a second SignIn set the nonce %+v, want %q again", c, nonce.Value)
	}
}

// Viewer lets a page that Allow opens to everyone know a member.
func TestViewer(t *testing.T) {
	open := &artifact.Published{Slug: "team", Visibility: artifact.Public, VersionNumber: 1, Review: true}
	view := func(token string) []*http.Cookie {
		return []*http.Cookie{{Name: "__Host-kazari_view", Value: token}}
	}
	for _, tt := range []struct {
		name    string
		cookies []*http.Cookie
		host    string
		comment bool
		// byKey and keyScopes describe the key the member signed in with.
		byKey     bool
		keyScopes []string
		want      gate.Access
	}{
		{name: "nobody", host: "team"},
		{name: "a member", cookies: view(viewToken), host: "team", want: gate.Access{Via: gate.ViaMember, Handle: "alice"}},
		{name: "a member signed in with a key that reviews", cookies: view(viewToken), host: "team",
			byKey: true, keyScopes: []string{auth.ScopeRead, auth.ScopeReview}, want: gate.Access{Via: gate.ViaMember, Handle: "alice"}},
		{name: "a member signed in with a read-only key", cookies: view(viewToken), host: "team",
			byKey: true, keyScopes: []string{auth.ScopeRead}, want: gate.Access{Via: gate.ViaMember, Handle: "alice", NoReview: true}},
		{name: "a member signed in on another host", cookies: view(viewToken), host: "team--v1"},
		{name: "a share link", cookies: view(linkToken), host: "team", want: gate.Access{Via: gate.ViaShareLink, Link: "aaaaaaaa", LinkLabel: "Acme"}},
		{name: "a share link with the right to comment", cookies: view(linkToken), host: "team--v1", comment: true,
			want: gate.Access{Via: gate.ViaShareLink, Link: "aaaaaaaa", LinkLabel: "Acme", MayComment: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture()
			fx.links.comment = tt.comment
			fx.sessions.byKey, fx.sessions.keyScopes = tt.byKey, tt.keyScopes
			got, err := fx.g.Viewer(request(http.MethodGet, "/.kazari/review/me", nil, tt.cookies...), open, tt.host)
			if err != nil || got != tt.want {
				t.Errorf("Viewer on %s = %+v, %v; want %+v", tt.host, got, err, tt.want)
			}
			if fx.links.opened != 0 {
				t.Errorf("Viewer counted %d uses of the share link, want none", fx.links.opened)
			}
		})
	}

	fx := newFixture()
	fx.sessions.err = errors.New("database down")
	if got, err := fx.g.Viewer(request(http.MethodGet, "/", nil, view(viewToken)...), open, "team"); err == nil || got != (gate.Access{}) {
		t.Errorf("Viewer while the sessions fail = %+v, %v; want nobody and the error", got, err)
	}
}

func queryOf(t *testing.T, location string) url.Values {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestSignOut(t *testing.T) {
	fx := newFixture()
	if rec := fx.reserved(request(http.MethodGet, gate.SignOutPath, navigate), team, "team"); !strings.Contains(rec.Body.String(), "Not signed in here") ||
		strings.Contains(rec.Body.String(), "<form") || !strings.Contains(rec.Body.String(), `href="`+signOutURL+`"`) {
		t.Fatalf("GET without a cookie: %q", rec.Body.String())
	}
	view := &http.Cookie{Name: "__Host-kazari_view", Value: viewToken}
	rec := fx.reserved(request(http.MethodGet, gate.SignOutPath, navigate, view), team, "team")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `action="/.kazari/signout"`) ||
		!strings.Contains(rec.Body.String(), `href="`+signOutURL+`"`) || len(fx.sessions.ended) != 0 {
		t.Fatalf("GET: status %d, ended %v, body %q", rec.Code, fx.sessions.ended, rec.Body.String())
	}

	rec = fx.reserved(request(http.MethodPost, gate.SignOutPath, http.Header{"Origin": {"https://evil.art.test"}}, view), team, "team")
	if rec.Code != http.StatusForbidden || len(fx.sessions.ended) != 0 {
		t.Fatalf("foreign POST: status %d, ended %v", rec.Code, fx.sessions.ended)
	}

	rec = fx.reserved(request(http.MethodPost, gate.SignOutPath, http.Header{"Origin": {"https://team.art.test"}}, view), team, "team")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Signed out of this page") ||
		!strings.Contains(rec.Body.String(), `href="`+signOutURL+`"`) {
		t.Fatalf("POST: status %d, body %q", rec.Code, rec.Body.String())
	}
	if got := fx.sessions.ended; len(got) != 1 || got[0] != "team "+viewToken {
		t.Fatalf("EndView calls = %q", got)
	}
	if c := cookie(rec, "__Host-kazari_view"); c == nil || c.MaxAge >= 0 {
		t.Fatalf("view cookie not cleared: %+v", c)
	}

	// A share link's cookie is dropped without touching any session.
	link := &http.Cookie{Name: "__Host-kazari_view", Value: linkToken}
	rec = fx.reserved(request(http.MethodPost, gate.SignOutPath, http.Header{"Sec-Fetch-Site": {"same-origin"}}, link), team, "team")
	if rec.Code != http.StatusOK || len(fx.sessions.ended) != 1 {
		t.Fatalf("share link sign-out: status %d, ended %v", rec.Code, fx.sessions.ended)
	}
}

func TestReservedUnknownPath(t *testing.T) {
	fx := newFixture()
	if rec := fx.reserved(request(http.MethodGet, "/.kazari/whatever", navigate), team, "team"); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
	if rec := fx.reserved(request(http.MethodPost, gate.CallbackPath, nil), team, "team"); rec.Code != http.StatusMethodNotAllowed ||
		rec.Header().Get("Allow") != "GET" {
		t.Fatalf("POST callback: status %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestInsecureCookies(t *testing.T) {
	fx := newFixture()
	fx.g = gate.New(fx.sessions, fx.links, gate.Options{SignInURL: signInURL, InsecureCookies: true, Now: func() time.Time { return now }})
	_, rec := fx.allow(request(http.MethodGet, "/", navigate), team, "team")
	c := cookie(rec, "kazari_nonce")
	if c == nil || c.Secure {
		t.Fatalf("nonce cookie = %+v", c)
	}
	if ok, _ := fx.allow(request(http.MethodGet, "/", nil, &http.Cookie{Name: "kazari_view", Value: viewToken}), team, "team"); !ok {
		t.Fatal("plain view cookie refused in insecure mode")
	}
}

func TestAdmits(t *testing.T) {
	fx := newFixture()
	for _, tc := range []struct {
		name, cookie string
		want         bool
	}{
		{"no cookie", "", false},
		{"view session", viewToken, true},
		{"share link", linkToken, true},
		{"unknown session", "someone-elses-token", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "https://team.art.test/sw.js", nil)
		if tc.cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-kazari_view", Value: tc.cookie})
		}
		got, err := fx.g.Admits(r, team, "team")
		if err != nil || got != tc.want {
			t.Errorf("%s: Admits = %t, %v, want %t", tc.name, got, err, tc.want)
		}
	}

	fx.sessions.err = errors.New("database is down")
	r := httptest.NewRequest(http.MethodGet, "https://team.art.test/sw.js", nil)
	r.AddCookie(&http.Cookie{Name: "__Host-kazari_view", Value: viewToken})
	if _, err := fx.g.Admits(r, team, "team"); err == nil {
		t.Error("a failed check admits or refuses without an error")
	}
}

// A private page opens for its owner and admins; another signed-in member is
// refused, not sent to sign in again, which would bring them straight back.
func TestAllowPrivate(t *testing.T) {
	view := &http.Cookie{Name: "__Host-kazari_view", Value: viewToken}
	for _, tt := range []struct {
		name  string
		owner string
		admin bool
		want  bool
	}{
		{"owner", "alice", false, true},
		{"another member", "bob", false, false},
		{"an admin", "bob", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture()
			fx.sessions.admin = tt.admin
			p := &artifact.Published{Slug: "team", VersionID: 1, VersionNumber: 1, Visibility: artifact.Private, Owner: tt.owner}
			ok, rec := fx.allow(request(http.MethodGet, "/", navigate, view), p, "team")
			if ok != tt.want {
				t.Errorf("Allow(private page of %s) with alice's session = %t (status %d), want %t", tt.owner, ok, rec.Code, tt.want)
			}
			if !tt.want && rec.Code != http.StatusForbidden {
				t.Errorf("refused navigation status = %d (Location %q), want %d", rec.Code, rec.Header().Get("Location"), http.StatusForbidden)
			}
			if !tt.want && !strings.Contains(rec.Body.String(), "This page is private") {
				t.Errorf("refused navigation body = %q, want the private page", rec.Body)
			}
		})
	}
}
