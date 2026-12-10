package dashboard_test

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/dashboard"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
)

// emptyDB is migrated once per package and copied for each test.
var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

var t0 = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

const password = "correct horse battery"

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type env struct {
	t         *testing.T
	clock     *clock
	users     *user.Service
	artifacts *artifact.Service
	shares    *artifact.ShareLinks
	pubs      *publisher.Service
	oauth     *oauth.Service
	signin    *signin.Service
	audit     *audit.Log
	jobs      *scheduler.Scheduler
	views     *views.Recorder
	admin     *httptest.Server
	signIn    *httptest.Server
	deps      dashboard.Deps
	opts      dashboard.Options
	// wide counts the queries that read every person or every owner.
	wide atomic.Int64
}

// wide counts the queries whose cost grows with the instance, by their
// spans, under a span for each request.
type wide struct {
	n *atomic.Int64
}

func (w wide) OnStart(_ context.Context, s sdktrace.ReadWriteSpan) {
	switch s.Name() {
	case "UserStore.ListUsers", "UserStore.ListAccounts":
		w.n.Add(1)
	}
}

func (wide) OnEnd(sdktrace.ReadOnlySpan)      {}
func (wide) Shutdown(context.Context) error   { return nil }
func (wide) ForceFlush(context.Context) error { return nil }

func traced(tp *sdktrace.TracerProvider, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, span := tp.Tracer("test").Start(r.Context(), "request")
		defer span.End()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func newEnv(t *testing.T, mutate func(*dashboard.Deps, *dashboard.Options)) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	emptyDB.Copy(t, path)
	e := &env{t: t, clock: &clock{now: t0}}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(wide{&e.wide}))
	t.Cleanup(func() { tp.Shutdown(context.Background()) })
	db, err := db.Open(ctx, path, db.Options{Telemetry: instrument.Providers{TracerProvider: tp}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	blobs, err := blob.NewFS(filepath.Join(dir, "blobs"), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	e.audit = audit.NewLog(db)
	e.users = user.New(db, e.audit, user.Options{
		Now:           e.clock.Now,
		LocalAccounts: true,
		// The identity check is on, for the person a test has it refuse.
		IdentityCheckEvery: checkEvery,
		IdentityTokens:     user.NewTokenSealer("a-token-key-of-thirty-two-chars!", provider, "kazari"),
		// The real parameters cost 64 MiB a hash.
		Argon2: user.Argon2{Memory: 64, Time: 1, Threads: 1},
		OnDisable: func(ctx context.Context, handle string) error {
			return e.oauth.RevokeAllForUser(ctx, handle)
		},
		EndSessions: func(ctx context.Context, handle string, keep int64) error {
			return e.signin.EndSessions(ctx, handle, keep)
		},
		RevokeGrants: func(ctx context.Context, handle string) error { return e.oauth.RevokeAllForUser(ctx, handle) },
	})
	if e.artifacts, err = artifact.New(db, blobs, e.users, e.audit, artifact.Options{
		Passwords: e.users, Now: e.clock.Now,
		Retention: units.Duration(30 * 24 * time.Hour), Tombstone: units.Duration(90 * 24 * time.Hour),
		DefaultGrace:    units.Duration(14 * 24 * time.Hour),
		MaxShareLinkTTL: 90 * 24 * time.Hour, DefaultVisibility: artifact.Public,
	}); err != nil {
		t.Fatal(err)
	}
	e.shares = artifact.NewShareLinks(e.artifacts)
	e.pubs = publisher.New(db, e.users, e.audit, publisher.Options{Audience: "https://api.art.test", Now: e.clock.Now})
	e.jobs = scheduler.New(scheduler.Options{Now: e.clock.Now},
		scheduler.Job{Name: "sweep", About: "Moves stale pages to the bin when their grace ends, and empties the bin.", Every: 15 * time.Minute, Run: func(ctx context.Context) error {
			_, err := e.artifacts.Sweep(ctx)
			return err
		}})

	e.admin = httptest.NewUnstartedServer(nil)
	e.signIn = httptest.NewUnstartedServer(nil)
	adminURL := "http://" + e.admin.Listener.Addr().String()
	signInURL := "http://" + e.signIn.Listener.Addr().String()
	e.signin = signin.New(db, signin.Deps{
		Users: e.users, Keys: e.users, Passwords: e.users, Audit: e.audit,
		ControlCallback: func(host string) (string, bool) {
			return adminURL + dashboard.CallbackPath, host == signin.HostAdmin
		},
	}, signin.Options{Origin: signInURL, Now: e.clock.Now, InsecureCookies: true})
	e.oauth = oauth.New(db, oauth.Deps{Users: e.users, Keys: e.users, SignIn: e.signin, Audit: e.audit},
		oauth.Options{Issuer: signInURL, Resource: signInURL + "/", Now: e.clock.Now, InsecureCookies: true})
	e.signIn.Config.Handler = e.oauth.Handler()

	e.views = views.NewRecorder(db, views.RecorderOptions{Readers: true, Now: e.clock.Now})
	deps := dashboard.Deps{
		Views:    views.New(db, e.artifacts, views.Options{Now: e.clock.Now}),
		Flags:    e.users,
		Sessions: e.signin, Users: e.users, Artifacts: e.artifacts, ShareLinks: e.shares, Grants: grantsAndSessions{e.oauth, e.signin},
		Audit: e.audit, Recorder: e.audit, Publishers: e.pubs,
		Jobs: e.jobs, Links: artifact.Links{URL: func(sub string) string {
			if sub == "" {
				return "https://art.test/"
			}
			return "https://" + sub + ".art.test/"
		}},
	}
	e.opts = dashboard.Options{
		URL: adminURL, SignInURL: signInURL + signin.PathSignIn, AccountURL: "https://art.test/account/",
		MCPURL: "https://mcp.art.test/", APIURL: "https://api.art.test/v1", BaseDomain: "art.test",
		LocalAccounts: true, InsecureCookies: true, Now: e.clock.Now, Started: t0, DataDir: dir, Analytics: views.Config{Readers: true},
		Lifecycle:       artifact.Lifecycle{Retention: units.Duration(30 * 24 * time.Hour), Tombstone: units.Duration(90 * 24 * time.Hour)},
		MaxShareLinkTTL: 90 * 24 * time.Hour,
	}
	if mutate != nil {
		mutate(&deps, &e.opts)
	}
	if deps.Views != nil {
		deps.Views = views.New(db, e.artifacts, views.Options{Config: e.opts.Analytics, Now: e.clock.Now})
	}
	e.deps = deps
	// As internal/app mounts it: the control hosts' default headers first.
	e.admin.Config.Handler = traced(tp, middleware.SecurityHeaders()(dashboard.New(deps, e.opts)))
	e.admin.Start()
	e.signIn.Start()
	t.Cleanup(e.admin.Close)
	t.Cleanup(e.signIn.Close)
	return e
}

func asAdmin() context.Context {
	return auth.ContextWithPrincipal(context.Background(), auth.Principal{Handle: "admin", Admin: true, Source: auth.SourceLocal})
}

func (e *env) person(handle string, role user.Role) *user.User {
	e.t.Helper()
	u, _, token, err := e.users.Invite(asAdmin(), user.InviteRequest{Handle: handle, Role: role})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.users.Redeem(context.Background(), token, user.RedeemRequest{Password: password}); err != nil {
		e.t.Fatal(err)
	}
	return u
}

func (e *env) publish(handle, slug string) *artifact.Artifact {
	e.t.Helper()
	a, _, err := e.artifacts.Create(context.Background(), artifact.Actor{Handle: handle}, artifact.CreateRequest{
		Slug: slug, Name: slug, Files: []artifact.FileInput{{Path: "index.html", Content: strings.NewReader("<h1>" + slug + "</h1>")}},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

type browser struct {
	e      *env
	client *http.Client
	token  string
	once   string
}

func (e *env) browser() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{e: e, client: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type response struct {
	*http.Response
	body string
}

func (b *browser) do(req *http.Request) response {
	b.e.t.Helper()
	resp, err := b.client.Do(req)
	if err != nil {
		b.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.e.t.Fatal(err)
	}
	if m := tokenRE.FindStringSubmatch(string(body)); m != nil {
		b.token = m[1]
	}
	if m := onceRE.FindStringSubmatch(string(body)); m != nil {
		b.once = m[1]
	}
	if strings.HasPrefix(req.URL.String(), b.e.admin.URL) {
		if err := checkFocus(string(body)); err != nil {
			b.e.t.Errorf("%s %s: %v", req.Method, req.URL.Path, err)
		}
	}
	return response{resp, string(body)}
}

var (
	tokenRE = regexp.MustCompile(`name="form_token" value="([^"]+)"`)
	onceRE  = regexp.MustCompile(`name="once" value="([^"]+)"`)
)

func (b *browser) navigate(target string) response {
	b.e.t.Helper()
	if strings.HasPrefix(target, "/") {
		target = b.e.admin.URL + target
	}
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		b.e.t.Fatal(err)
	}
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-Site", "none")
	return b.do(req)
}

func (b *browser) get(path string) response {
	b.e.t.Helper()
	r := b.navigate(path)
	for range 5 {
		if r.StatusCode != http.StatusSeeOther && r.StatusCode != http.StatusFound {
			break
		}
		loc := r.Header.Get("Location")
		if !strings.HasPrefix(loc, "/") {
			break
		}
		r = b.navigate(loc)
	}
	if r.StatusCode != http.StatusOK {
		b.e.t.Fatalf("GET %s: status %d: %s", path, r.StatusCode, r.body)
	}
	return r
}

func (b *browser) post(path string, form url.Values) response {
	b.e.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	if _, ok := form["form_token"]; !ok {
		form.Set("form_token", b.token)
	}
	if _, ok := form["once"]; !ok {
		form.Set("once", b.once)
	}
	return b.postRaw(path, form, b.e.admin.URL)
}

func (b *browser) postRaw(path string, form url.Values, origin string) response {
	b.e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, b.e.admin.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		b.e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return b.do(req)
}

func (b *browser) submit(path string, form url.Values) response {
	b.e.t.Helper()
	r := b.post(path, form)
	if r.StatusCode != http.StatusSeeOther {
		b.e.t.Fatalf("POST %s: status %d, want 303: %s", path, r.StatusCode, r.body)
	}
	return b.get(r.Header.Get("Location"))
}

func (e *env) signedIn(handle string) *browser {
	e.t.Helper()
	b := e.browser()
	r := b.navigate("/")
	if r.StatusCode != http.StatusFound || !strings.HasPrefix(r.Header.Get("Location"), e.signIn.URL) {
		e.t.Fatalf("dashboard without a session: status %d to %q", r.StatusCode, r.Header.Get("Location"))
	}
	b.signInAt(r.Header.Get("Location"), url.Values{"login": {handle}, "password": {password}})
	return b
}

func (b *browser) signInAt(signInURL string, form url.Values) response {
	b.e.t.Helper()
	u, err := url.Parse(signInURL)
	if err != nil {
		b.e.t.Fatal(err)
	}
	for _, k := range []string{"host", "path", "nonce"} {
		form.Set(k, u.Query().Get(k))
	}
	req, _ := http.NewRequest(http.MethodPost, b.e.signIn.URL+signin.PathSignIn, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", b.e.signIn.URL)
	r := b.do(req)
	if r.StatusCode != http.StatusFound || !strings.HasPrefix(r.Header.Get("Location"), b.e.admin.URL+dashboard.CallbackPath) {
		b.e.t.Fatalf("sign-in: status %d to %q: %s", r.StatusCode, r.Header.Get("Location"), r.body)
	}
	return b.navigate(r.Header.Get("Location"))
}

func (e *env) events(action string) []audit.Event {
	e.t.Helper()
	p, err := e.audit.List(context.Background(), audit.Query{Actions: []string{action}})
	if err != nil {
		e.t.Fatal(err)
	}
	return p.Events
}

func TestSignInToDashboard(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	b := e.browser()

	r := b.navigate("/people?role=admin")
	loc, err := url.Parse(r.Header.Get("Location"))
	if err != nil || r.StatusCode != http.StatusFound || loc.Query().Get("host") != signin.HostAdmin || loc.Query().Get("path") != "/people?role=admin" {
		t.Fatalf("without a session: status %d to %q", r.StatusCode, r.Header.Get("Location"))
	}
	r = b.signInAt(r.Header.Get("Location"), url.Values{"login": {"boss"}, "password": {password}})
	if r.StatusCode != http.StatusFound || r.Header.Get("Location") != "/people?role=admin" {
		t.Fatalf("callback: status %d to %q: %s", r.StatusCode, r.Header.Get("Location"), r.body)
	}
	ev := e.events(audit.DashboardSignIn)
	if len(ev) != 1 || ev[0].Actor != "boss" || ev[0].Details["credential"] != "session" {
		t.Errorf("sign-in audit = %+v", ev)
	}

	r = b.navigate("/no-such-page")
	if r.StatusCode != http.StatusNotFound || !strings.Contains(r.body, "boss · admin") || !strings.Contains(r.body, `action="/session/signout"`) {
		t.Fatalf("a page of the dashboard: status %d: %s", r.StatusCode, r.body)
	}
	for name, want := range map[string]string{
		"Content-Security-Policy":      middleware.PageCSP,
		"Cross-Origin-Resource-Policy": "same-origin",
		"X-Frame-Options":              "DENY",
		"Cache-Control":                "no-store",
		"Referrer-Policy":              "no-referrer",
	} {
		if got := r.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	r = b.post("/session/signout", nil)
	if r.StatusCode != http.StatusOK || !strings.Contains(r.body, "Signed out") {
		t.Fatalf("sign-out: status %d: %s", r.StatusCode, r.body)
	}
	if r = b.navigate("/"); r.StatusCode != http.StatusFound {
		t.Errorf("after sign-out: status %d, want a redirect to sign in", r.StatusCode)
	}
	if n, _ := e.signin.CountSessions(context.Background(), "boss"); n != 0 {
		t.Errorf("%d sessions outlived the sign-out", n)
	}
}

func TestCallbackRejectsForeignCode(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	b := e.browser()
	r := b.navigate("/")
	u, _ := url.Parse(r.Header.Get("Location"))
	form := url.Values{"login": {"boss"}, "password": {password}, "host": {u.Query().Get("host")}, "path": {"/"}, "nonce": {u.Query().Get("nonce")}}
	req, _ := http.NewRequest(http.MethodPost, e.signIn.URL+signin.PathSignIn, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.signIn.URL)
	callback := b.do(req).Header.Get("Location")

	// The code is bound to the browser that asked for it.
	thief := e.browser()
	r = thief.navigate(callback)
	if r.StatusCode != http.StatusBadRequest || !strings.Contains(r.body, "Sign-in took too long") || !strings.Contains(r.body, "in the same browser, with cookies allowed for this site.") {
		t.Fatalf("a code in another browser: status %d: %s", r.StatusCode, r.body)
	}
	if r = thief.navigate("/"); r.StatusCode != http.StatusFound {
		t.Errorf("the other browser was let in: status %d", r.StatusCode)
	}
	if ev := e.events(audit.DashboardSignIn); len(ev) != 0 {
		t.Errorf("a refused sign-in was recorded: %+v", ev)
	}
}

func TestMemberIsRefused(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	e.person("ana", "")
	b := e.browser()
	r := b.navigate("/")
	r = b.signInAt(r.Header.Get("Location"), url.Values{"login": {"ana"}, "password": {password}})
	if r.StatusCode != http.StatusFound {
		t.Fatalf("callback: status %d", r.StatusCode)
	}
	r = b.navigate("/")
	if r.StatusCode != http.StatusForbidden || !strings.Contains(r.body, "Not an admin") || !strings.Contains(r.body, "https://art.test/account/") {
		t.Fatalf("a member on the dashboard: status %d: %s", r.StatusCode, r.body)
	}
	if strings.Contains(r.body, `class="nav"`) {
		t.Error("a member was shown the dashboard's navigation")
	}
	if ev := e.events(audit.DashboardSignIn); len(ev) != 0 {
		t.Errorf("a member's sign-in was recorded as a dashboard sign-in: %+v", ev)
	}
	// The page offers the member a way out, which must work for them.
	if r = b.post("/session/signout", nil); r.StatusCode != http.StatusOK || !strings.Contains(r.body, "Signed out") {
		t.Errorf("a member signing out: status %d: %s", r.StatusCode, r.body)
	}
	if n, _ := e.signin.CountSessions(context.Background(), "ana"); n != 0 {
		t.Errorf("%d sessions outlived the member's sign-out", n)
	}
}

// A session opened with an API key has admin rights only with the admin scope.
func TestKeySessionNeedsAdminScope(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	ctx := context.Background()
	_, memberKey, err := e.users.IssueKey(ctx, user.IssueKeyRequest{Handle: "boss", Scopes: auth.MemberScopes})
	if err != nil {
		t.Fatal(err)
	}
	adminKey, adminSecret, err := e.users.IssueKey(ctx, user.IssueKeyRequest{Handle: "boss", Scopes: auth.AllScopes})
	if err != nil {
		t.Fatal(err)
	}

	b := e.browser()
	r := b.navigate("/")
	b.signInAt(r.Header.Get("Location"), url.Values{"api_key": {memberKey}})
	if r = b.navigate("/"); r.StatusCode != http.StatusForbidden || !strings.Contains(r.body, "does not hold the admin scope") {
		t.Fatalf("an admin's member key on the dashboard: status %d: %s", r.StatusCode, r.body)
	}

	b = e.browser()
	r = b.navigate("/")
	b.signInAt(r.Header.Get("Location"), url.Values{"api_key": {adminSecret}})
	if r = b.navigate("/x"); r.StatusCode != http.StatusNotFound || !strings.Contains(r.body, "boss · admin") {
		t.Fatalf("an admin key on the dashboard: status %d: %s", r.StatusCode, r.body)
	}
	if ev := e.events(audit.DashboardSignIn); len(ev) != 1 || ev[0].Details["credential"] != "session:"+adminKey.Prefix {
		t.Errorf("sign-in audit = %+v", ev)
	}
	if err := e.users.RevokeKey(ctx, user.KeyRef{Handle: "boss", Prefix: adminKey.Prefix}); err != nil {
		t.Fatal(err)
	}
	if r = b.navigate("/x"); r.StatusCode != http.StatusFound {
		t.Errorf("after the key was revoked: status %d, want a redirect to sign in", r.StatusCode)
	}
}

func TestAdminChecksEveryRequest(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	e.person("second", user.RoleAdmin)
	b := e.signedIn("second")
	if r := b.navigate("/x"); r.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", r.StatusCode)
	}
	if _, err := e.users.UpdateUser(asAdmin(), "second", user.UpdateUserRequest{Role: ptr(user.RoleMember)}); err != nil {
		t.Fatal(err)
	}
	if r := b.navigate("/x"); r.StatusCode != http.StatusForbidden {
		t.Errorf("after a demotion: status %d, want 403", r.StatusCode)
	}
	if _, err := e.users.UpdateUser(asAdmin(), "second", user.UpdateUserRequest{Role: ptr(user.RoleAdmin)}); err != nil {
		t.Fatal(err)
	}
	if r := b.navigate("/x"); r.StatusCode != http.StatusNotFound {
		t.Errorf("after being made an admin again: status %d", r.StatusCode)
	}
	if _, err := e.users.UpdateUser(asAdmin(), "second", user.UpdateUserRequest{Disabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	if r := b.navigate("/x"); r.StatusCode != http.StatusFound {
		t.Errorf("after being disabled: status %d, want a redirect to sign in", r.StatusCode)
	}
}

//go:fix inline
func ptr[T any](v T) *T { return new(v) }

func TestExpiredSession(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	b := e.signedIn("boss")
	b.navigate("/x")
	e.clock.Advance(signin.DefaultSessionTTL)
	if r := b.navigate("/people"); r.StatusCode != http.StatusFound || !strings.HasPrefix(r.Header.Get("Location"), e.signIn.URL) {
		t.Errorf("an expired session: status %d to %q, want a redirect to sign in", r.StatusCode, r.Header.Get("Location"))
	}
	req, _ := http.NewRequest(http.MethodGet, e.admin.URL+"/people", nil)
	if r := b.do(req); r.StatusCode != http.StatusUnauthorized {
		t.Errorf("an expired session, not a navigation: status %d, want 401", r.StatusCode)
	}
	if r := b.post("/session/signout", nil); r.StatusCode != http.StatusOK || !strings.Contains(r.body, "Signed out") {
		t.Errorf("signing out after the session expired: status %d: %s", r.StatusCode, r.body)
	}
}

func TestChangesNeedOriginAndToken(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	b := e.signedIn("boss")
	b.navigate("/x")
	good := url.Values{"form_token": {b.token}}

	for name, origin := range map[string]string{
		"a sibling artifact": "https://demo.art.test",
		"the sign-in host":   e.signIn.URL,
		"another site":       "https://evil.example",
	} {
		if r := b.postRaw("/session/signout", good, origin); r.StatusCode != http.StatusForbidden {
			t.Errorf("a form posted from %s: status %d, want 403", name, r.StatusCode)
		}
	}
	for name, form := range map[string]url.Values{
		"no token":         {},
		"an empty token":   {"form_token": {""}},
		"a made-up token":  {"form_token": {"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}},
		"the cookie value": {"form_token": {cookieValue(t, b, e.admin.URL, "kazari_admin")}},
	} {
		r := b.postRaw("/session/signout", form, e.admin.URL)
		if r.StatusCode != http.StatusForbidden || !strings.Contains(r.body, "This form has expired") {
			t.Errorf("a form with %s: status %d: %s", name, r.StatusCode, r.body)
		}
	}
	if n, _ := e.signin.CountSessions(context.Background(), "boss"); n != 1 {
		t.Fatalf("a refused form signed the admin out: %d sessions", n)
	}
	if r := b.navigate("/session/signout"); r.StatusCode == http.StatusOK || r.StatusCode == http.StatusFound {
		t.Errorf("GET of an action: status %d", r.StatusCode)
	}
	if n, _ := e.signin.CountSessions(context.Background(), "boss"); n != 1 {
		t.Errorf("a GET signed the admin out: %d sessions", n)
	}
	e.person("second", user.RoleAdmin)
	other := e.signedIn("second")
	other.navigate("/x")
	if r := b.postRaw("/session/signout", url.Values{"form_token": {other.token}}, e.admin.URL); r.StatusCode != http.StatusForbidden {
		t.Errorf("a form with another session's token: status %d, want 403", r.StatusCode)
	}
}

func cookieValue(t *testing.T, b *browser, rawURL, name string) string {
	t.Helper()
	u, _ := url.Parse(rawURL)
	for _, c := range b.client.Jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	t.Fatalf("no cookie %s", name)
	return ""
}

// A page of another origin cannot read the dashboard, whatever cookies the browser sends.
func TestCrossOriginReadsRefused(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	b := e.signedIn("boss")
	req, _ := http.NewRequest(http.MethodGet, e.admin.URL+"/people", nil)
	req.Header.Set("Sec-Fetch-Site", "same-site")
	req.Header.Set("Sec-Fetch-Mode", "no-cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	if r := b.do(req); r.StatusCode != http.StatusForbidden {
		t.Errorf("an artifact's fetch of a dashboard page: status %d, want 403", r.StatusCode)
	}
}

func TestAssets(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	b := e.signedIn("boss")
	r := b.navigate("/x")
	m := regexp.MustCompile(`href="(/assets/theme\.[0-9a-f]+\.css)"`).FindStringSubmatch(r.body)
	if m == nil {
		t.Fatalf("no stylesheet in %s", r.body)
	}
	css := e.browser().navigate(m[1])
	if css.StatusCode != http.StatusOK || !strings.Contains(css.Header.Get("Cache-Control"), "immutable") ||
		!strings.HasPrefix(css.Header.Get("Content-Type"), "text/css") {
		t.Errorf("stylesheet: status %d, Cache-Control %q, Content-Type %q", css.StatusCode, css.Header.Get("Cache-Control"), css.Header.Get("Content-Type"))
	}
}

type grantsAndSessions struct {
	*oauth.Service
	sessions *signin.Service
}

func (g grantsAndSessions) EndSessions(ctx context.Context, handle string, keep int64) error {
	return g.sessions.EndSessions(ctx, handle, keep)
}

func (g grantsAndSessions) CountSessions(ctx context.Context, handle string) (int, error) {
	return g.sessions.CountSessions(ctx, handle)
}
