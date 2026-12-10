package account_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/account"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/passkey"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

var t0 = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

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

const (
	password = "correct horse battery"
	adminURL = "https://admin.art.test"
	// sibling is an artifact host of the same site, where member-authored script runs.
	sibling = "https://demo.art.test"
)

type envOptions struct {
	noLocal   bool          // people sign in with API keys only
	noAdmin   bool          // the dashboard is off
	maxKeys   int           // user.Options.MaxKeys
	maxKeyTTL time.Duration // auth.tokens.max_key_ttl, for the service and the page
	telemetry instrument.Providers
	grants    func(account.Grants) account.Grants
	shared    bool
	noReview  bool
}

type env struct {
	t      *testing.T
	clock  *clock
	users  *user.Service
	oauth  *oauth.Service
	signin *signin.Service
	audit  *audit.Log
	arts   *artifact.Service
	shares *artifact.ShareLinks
	review *review.Service
	views  *views.Recorder
	apex   *httptest.Server
	mcp    *httptest.Server
}

func newEnv(t *testing.T, eo envOptions) *env {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	e := &env{t: t, clock: &clock{now: t0}, audit: audit.NewLog(db)}
	e.apex = httptest.NewUnstartedServer(nil)
	e.mcp = httptest.NewUnstartedServer(nil)
	apexURL := "http://" + e.apex.Listener.Addr().String()
	mcpURL := "http://" + e.mcp.Listener.Addr().String()

	e.users = user.New(db, e.audit, user.Options{
		Now: e.clock.Now,
		// As internal/app wires it.
		OnDisable: func(ctx context.Context, handle string) error { return e.oauth.RevokeAllForUser(ctx, handle) },
		EndSessions: func(ctx context.Context, handle string, keep int64) error {
			return e.signin.EndSessions(ctx, handle, keep)
		},
		RevokeGrants:  func(ctx context.Context, handle string) error { return e.oauth.RevokeAllForUser(ctx, handle) },
		LocalAccounts: !eo.noLocal,
		MaxKeys:       eo.maxKeys,
		MaxKeyTTL:     eo.maxKeyTTL,
		// The real parameters cost 64 MiB a hash.
		Argon2: user.Argon2{Memory: 64, Time: 1, Threads: 1},
	})
	blobs, err := blob.NewFS(filepath.Join(t.TempDir(), "blobs"), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	policy := artifact.WriteOwner
	if eo.shared {
		policy = artifact.WriteShared
	}
	if e.arts, err = artifact.New(db, blobs, e.users, e.audit, artifact.Options{
		Passwords: e.users, Now: e.clock.Now, WritePolicy: policy,
		DefaultGrace: units.Duration(14 * 24 * time.Hour), Retention: units.Duration(30 * 24 * time.Hour),
		MaxShareLinkTTL: 30 * 24 * time.Hour, DefaultVisibility: artifact.Public,
		Review: !eo.noReview,
	}); err != nil {
		t.Fatal(err)
	}
	e.shares = artifact.NewShareLinks(e.arts)
	e.review = review.New(db, e.arts, e.audit, review.Options{Enabled: !eo.noReview, Now: e.clock.Now})
	var (
		passwords signin.Passwords
		keys      *passkey.Service
	)
	if !eo.noLocal {
		passwords = e.users
		var err error
		keys, err = passkey.New(e.users, passkey.Options{RPID: "art.test", Origins: []string{apexURL, mcpURL}, Now: e.clock.Now})
		if err != nil {
			t.Fatal(err)
		}
	}
	signInDeps := signin.Deps{
		Users: e.users, Keys: e.users, Passwords: passwords, Audit: e.audit,
		ControlCallback: func(host string) (string, bool) {
			return apexURL + account.CallbackPath, host == signin.HostAccount
		},
	}
	if keys != nil {
		signInDeps.Passkeys = keys
	}
	e.signin = signin.New(db, signInDeps, signin.Options{
		Origin: mcpURL, Now: e.clock.Now, InsecureCookies: true,
	})
	e.oauth = oauth.New(db, oauth.Deps{Users: e.users, Keys: e.users, SignIn: e.signin, Audit: e.audit}, oauth.Options{
		Issuer:          mcpURL,
		Resource:        mcpURL + "/",
		Now:             e.clock.Now,
		InsecureCookies: true,
	})
	opts := account.Options{
		URL:             apexURL,
		SignInURL:       mcpURL + signin.PathSignIn,
		AdminURL:        adminURL,
		MCPURL:          mcpURL + "/",
		APIURL:          "https://api.art.test/v1",
		LocalAccounts:   !eo.noLocal,
		MaxKeyTTL:       eo.maxKeyTTL,
		MaxShareLinkTTL: 30 * 24 * time.Hour,
		InsecureCookies: true,
		Now:             e.clock.Now,
		Telemetry:       eo.telemetry,
	}
	if eo.noAdmin {
		opts.AdminURL = ""
	}
	var grants account.Grants = grantsAndSessions{e.oauth, e.signin}
	if eo.grants != nil {
		grants = eo.grants(grants)
	}
	e.views = views.NewRecorder(db, views.RecorderOptions{Now: e.clock.Now})
	deps := account.Deps{
		Sessions: e.signin, Users: e.users, Grants: grants, Artifacts: e.arts, ShareLinks: e.shares, Audit: e.audit,
		Comments: e.review, Views: views.New(db, e.arts, views.Options{Readers: true, Now: e.clock.Now}),
		Links: artifact.Links{URL: func(sub string) string {
			if sub == "" {
				return "https://art.test/"
			}
			return "https://" + sub + ".art.test/"
		}},
	}
	if keys != nil {
		deps.Passkeys = keys
	}
	e.apex.Config.Handler = middleware.RealIP(addressHeader)(account.New(deps, opts))
	e.mcp.Config.Handler = middleware.RealIP(addressHeader)(e.oauth.Handler())
	e.apex.Start()
	e.mcp.Start()
	t.Cleanup(e.apex.Close)
	t.Cleanup(e.mcp.Close)
	return e
}

type grantsAndSessions struct {
	*oauth.Service
	sessions *signin.Service
}

func (g grantsAndSessions) EndSessions(ctx context.Context, handle string, keep int64) error {
	return g.sessions.EndSessions(ctx, handle, keep)
}

var asAdmin = auth.ContextWithPrincipal(context.Background(), auth.Principal{Handle: "admin", Admin: true})

func (e *env) invite(handle string, role user.Role) string {
	e.t.Helper()
	_, _, token, err := e.users.Invite(asAdmin, user.InviteRequest{Handle: handle, Role: role})
	if err != nil {
		e.t.Fatal(err)
	}
	return token
}

func (e *env) page(owner, slug, name string, v artifact.Visibility) {
	e.t.Helper()
	_, _, err := e.arts.Create(context.Background(), artifact.Actor{Handle: owner}, artifact.CreateRequest{
		Slug: slug, Name: name, Visibility: v,
		Files: []artifact.FileInput{{Path: "index.html", Content: strings.NewReader("<p>" + slug + "</p>")}},
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) person(handle string, role user.Role) {
	e.t.Helper()
	if _, err := e.users.Redeem(context.Background(), e.invite(handle, role), user.RedeemRequest{Password: password}); err != nil {
		e.t.Fatal(err)
	}
}

type browser struct {
	e    *env
	c    *http.Client
	once string // the single-use value of the last page that carried one
	addr string // the client address of its requests; "" is the loopback address
}

const addressHeader = "X-Forwarded-For"

func (e *env) browser() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{e: e, c: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (e *env) browserAt(addr string) *browser {
	b := e.browser()
	b.addr = addr
	return b
}

// failFor sends attempt, which is refused each time, for d: each one the moment the wait before it ends.
func (e *env) failFor(d time.Duration, attempt func() *http.Response) {
	e.t.Helper()
	for end := e.clock.Now().Add(d); e.clock.Now().Before(end); {
		resp := attempt()
		switch resp.StatusCode {
		case http.StatusUnprocessableEntity:
		case http.StatusTooManyRequests:
			wait, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			e.clock.Advance(time.Duration(wait) * time.Second)
		default:
			e.t.Fatalf("a refused attempt: status %d, want 422 or 429", resp.StatusCode)
		}
	}
}

func (b *browser) do(req *http.Request) (*http.Response, string) {
	b.e.t.Helper()
	if b.addr != "" {
		req.Header.Set(addressHeader, b.addr)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.e.t.Fatal(err)
	}
	if strings.HasPrefix(resp.Request.URL.String(), b.e.apex.URL) {
		checkPage(b.e, resp, string(body))
	}
	if m := onceValue.FindStringSubmatch(string(body)); m != nil {
		b.once = m[1]
	}
	return resp, string(body)
}

func (b *browser) get(path string) (*http.Response, string) {
	b.e.t.Helper()
	return b.getURL(b.e.apex.URL + path)
}

func (b *browser) getURL(target string) (*http.Response, string) {
	b.e.t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		b.e.t.Fatal(err)
	}
	req.Header.Set("Accept", "text/html")
	return b.do(req)
}

// post sends a link's form as the page that link opened wrote it, with the value tying it
// to the link, unless the test names its own; a key-making form takes the last page's single-use value.
func (b *browser) post(path string, form url.Values) (*http.Response, string) {
	b.e.t.Helper()
	if _, named := form["once"]; !named && b.once != "" {
		form.Set("once", b.once)
	}
	if _, named := form["form_token"]; !named && linkPath.MatchString(path) {
		if token := b.linkCookie(); token != "" {
			form.Set("form_token", account.LinkFormToken(token))
		}
	}
	return b.postFrom(b.e.apex.URL, b.e.apex.URL+path, form)
}

func (b *browser) linkCookie() string {
	apex, _ := url.Parse(b.e.apex.URL)
	for _, c := range b.c.Jar.Cookies(apex) {
		if c.Name == "kazari_link" {
			return c.Value
		}
	}
	return ""
}

// expireLinkCookie drops the link's cookie as a browser does after its Max-Age, which
// the jar would measure by the wall clock rather than the test's.
func (b *browser) expireLinkCookie() {
	apex, _ := url.Parse(b.e.apex.URL)
	b.c.Jar.SetCookies(apex, []*http.Cookie{{Name: "kazari_link", Path: "/", MaxAge: -1}})
}

func (b *browser) expireNonceCookie() {
	apex, _ := url.Parse(b.e.apex.URL)
	b.c.Jar.SetCookies(apex, []*http.Cookie{{Name: "kazari_account_nonce", Path: "/", MaxAge: -1}})
}

func (b *browser) postFrom(origin, target string, form url.Values) (*http.Response, string) {
	b.e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		b.e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	return b.do(req)
}

func (b *browser) signIn(login, secret string) {
	b.e.t.Helper()
	t := b.e.t
	resp, _ := b.get("/account/")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), b.e.mcp.URL+signin.PathSignIn+"?") {
		t.Fatalf("account page without a session: status %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	signIn, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := signIn.Query()
	if q.Get("host") != signin.HostAccount || q.Get("path") != "/account/" {
		t.Fatalf("sign-in query = %v", q)
	}
	form := url.Values{"host": {q.Get("host")}, "path": {q.Get("path")}, "nonce": {q.Get("nonce")}}
	if strings.HasPrefix(secret, user.KeyPrefix) {
		form.Set("api_key", secret)
	} else {
		form.Set("login", login)
		form.Set("password", secret)
	}
	resp, body := b.postFrom(b.e.mcp.URL, b.e.mcp.URL+signin.PathSignIn, form)
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), b.e.apex.URL+account.CallbackPath+"?code=") {
		t.Fatalf("sign-in: status %d to %q: %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	resp, body = b.getURL(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/account/" {
		t.Fatalf("callback: status %d to %q: %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
}

func (b *browser) welcomed(resp *http.Response) {
	b.e.t.Helper()
	t := b.e.t
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, b.e.mcp.URL+signin.PathSignIn+"?") ||
		!strings.Contains(loc, signin.ParamHandoff+"=") {
		t.Fatalf("the link's form: status %d to %q, want the sign-in host with a handoff", resp.StatusCode, loc)
	}
	resp, body := b.getURL(loc)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="`+signin.ParamHandoff+`"`) {
		t.Fatalf("the handoff: status %d: %s, want the page to continue", resp.StatusCode, body)
	}
	form := url.Values{}
	for _, m := range hiddenField.FindAllStringSubmatch(body, -1) {
		form.Add(m[1], html.UnescapeString(m[2]))
	}
	resp, body = b.postFrom(b.e.mcp.URL, b.e.mcp.URL+signin.PathSignIn, form)
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), b.e.apex.URL+account.CallbackPath+"?code=") {
		t.Fatalf("continuing the handoff: status %d to %q: %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	resp, body = b.getURL(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/account/" {
		t.Fatalf("callback after the handoff: status %d to %q: %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
}

func (b *browser) page() string {
	b.e.t.Helper()
	resp, body := b.get("/account/")
	if resp.StatusCode != http.StatusOK {
		b.e.t.Fatalf("account page: status %d: %s", resp.StatusCode, body)
	}
	return body
}

var (
	formToken   = regexp.MustCompile(`name="form_token" value="([^"]+)"`)
	onceValue   = regexp.MustCompile(`name="once" value="([^"]+)"`)
	hiddenField = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)
)

func (b *browser) token() string {
	b.e.t.Helper()
	m := formToken.FindStringSubmatch(b.page())
	if m == nil {
		b.e.t.Fatal("the account page carries no form token")
	}
	return m[1]
}

func (b *browser) signedIn() bool {
	b.e.t.Helper()
	resp, _ := b.get("/account/")
	return resp.StatusCode == http.StatusOK
}

func (b *browser) openLink(purpose, token string) (*http.Response, string) {
	b.e.t.Helper()
	resp, _ := b.get("/account/" + purpose + "?token=" + token)
	if resp.StatusCode != http.StatusSeeOther {
		return resp, ""
	}
	if loc := resp.Header.Get("Location"); loc != "/account/"+purpose {
		b.e.t.Fatalf("the link redirected to %q, want the clean address", loc)
	}
	return b.get("/account/" + purpose)
}

func (b *browser) connect(clientName string) string {
	b.e.t.Helper()
	return b.connectWith(clientName, "")
}

// connectWith approves with key when it is not "": one of the signed-in person's own, or
// anyone's where keys alone sign in and the browser need not be signed in.
func (b *browser) connectWith(clientName, key string) string {
	b.e.t.Helper()
	t := b.e.t
	const redirect = "https://app.example/cb"
	meta, _ := json.Marshal(map[string]any{"client_name": clientName, "redirect_uris": []string{redirect}})
	req, _ := http.NewRequest(http.MethodPost, b.e.mcp.URL+"/oauth/register", strings.NewReader(string(meta)))
	req.Header.Set("Content-Type", "application/json")
	resp, body := b.do(req)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: status %d: %s", resp.StatusCode, body)
	}
	var client struct {
		ID string `json:"client_id"`
	}
	if err := json.Unmarshal([]byte(body), &client); err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	resp, body = b.getURL(b.e.mcp.URL + "/oauth/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {client.ID}, "redirect_uri": {redirect},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}.Encode())
	if resp.StatusCode != http.StatusSeeOther && (key == "" || resp.StatusCode != http.StatusOK) {
		t.Fatalf("authorize when signed in: status %d: %s", resp.StatusCode, body)
	}
	var requestID string
	mcp, _ := url.Parse(b.e.mcp.URL)
	for _, c := range b.c.Jar.Cookies(mcp) {
		if c.Name == oauth.InsecureCookieName {
			requestID = c.Value
		}
	}
	consent := url.Values{"request_id": {requestID}, "action": {"approve"}}
	if key != "" {
		consent.Set("api_key", key)
	}
	resp, body = b.postFrom(b.e.mcp.URL, b.e.mcp.URL+"/oauth/consent", consent)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("consent: status %d: %s", resp.StatusCode, body)
	}
	target, _ := strings.CutPrefix(resp.Header.Get("Refresh"), "0; url=")
	loc, _ := url.Parse(target)
	resp, body = b.postFrom(b.e.mcp.URL, b.e.mcp.URL+"/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {client.ID}, "redirect_uri": {redirect},
		"code": {loc.Query().Get("code")}, "code_verifier": {verifier},
	})
	var tokens struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(body), &tokens); err != nil || tokens.AccessToken == "" {
		t.Fatalf("token: status %d: %s", resp.StatusCode, body)
	}
	return tokens.AccessToken
}

var (
	inlineScript = regexp.MustCompile(`<script(?:\s[^>]*)?>\s*[^<\s]`)
	assetRef     = regexp.MustCompile(`<(?:link|script|img)\b[^>]*\b(?:href|src)="([^"]*)"`)
	linkPath     = regexp.MustCompile(`^/account/(invite|reset|setup)$`)
	recoverPath  = regexp.MustCompile(`^/account/recover$`)
	openTag      = regexp.MustCompile(`<[a-z][^>]*>`)
	describedBy  = regexp.MustCompile(` aria-describedby="([^"]*)"`)
	// A random token can hold a prefix's letters, so a prefix counts only
	// where a token starts.
	secretStart = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])(?:` + regexp.QuoteMeta(user.LinkPrefix) + `|` + regexp.QuoteMeta(user.KeyPrefix) + `)`)
)

func carriesSecret(s string) bool { return secretStart.MatchString(s) }

func checkPage(e *env, resp *http.Response, body string) {
	t := e.t
	t.Helper()
	where := resp.Request.Method + " " + resp.Request.URL.Path
	if strings.HasPrefix(resp.Request.URL.Path, "/account/assets/") {
		return
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", where, got)
	}
	if carriesSecret(resp.Header.Get("Location")) {
		t.Errorf("%s: a secret in the redirect to %q", where, resp.Header.Get("Location"))
	}
	for _, c := range resp.Cookies() {
		if carriesSecret(c.Value) && c.Name != "kazari_link" {
			t.Errorf("%s: a secret in the cookie %s", where, c.Name)
		}
	}
	for _, c := range resp.Cookies() {
		if !c.HttpOnly || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode {
			t.Errorf("%s: cookie %s = %+v", where, c.Name, c)
		}
	}
	csp := resp.Header.Get("Content-Security-Policy")
	want := middleware.PageCSP
	if recoverPath.MatchString(resp.Request.URL.Path) && strings.Contains(body, "<form") {
		// The recovery form ends on the sign-in host.
		want = strings.Replace(want, "form-action 'self'", "form-action 'self' "+e.mcp.URL, 1)
	}
	if linkPath.MatchString(resp.Request.URL.Path) && strings.Contains(body, "<form") && strings.Contains(body, `name="password"`) {
		// A link's form ends on the sign-in host or the dashboard, and only
		// form-action is widened for it.
		extra := " " + e.mcp.URL
		if strings.Contains(csp, adminURL) {
			extra += " " + adminURL
		}
		want = strings.Replace(want, "form-action 'self'", "form-action 'self'"+extra, 1)
	}
	if csp != want {
		t.Errorf("%s: Content-Security-Policy = %q, want %q", where, csp, want)
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" || resp.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Errorf("%s: framing headers = %q, %q", where, resp.Header.Get("X-Frame-Options"), resp.Header.Get("Cross-Origin-Resource-Policy"))
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return
	}
	for _, bad := range []string{" style=", "<style", "javascript:"} {
		if strings.Contains(body, bad) {
			t.Errorf("%s: the page holds %q", where, bad)
		}
	}
	if inlineScript.MatchString(body) {
		t.Errorf("%s: the page holds an inline script", where)
	}
	for _, m := range assetRef.FindAllStringSubmatch(body, -1) {
		if !strings.HasPrefix(m[1], "/account/assets/") {
			t.Errorf("%s: asset %q is not served under /account/assets/", where, m[1])
		}
	}
	if err := checkFocus(body); err != nil {
		t.Errorf("%s: %v", where, err)
	}
}

// checkFocus reports a page that takes the person anywhere but to what a refusal marked: the first
// field marked invalid or, with none marked, an alert. A page that refused nothing focuses nothing,
// so its confirmation stays in view.
func checkFocus(body string) error {
	var invalid string
	var focused []string
	for _, tag := range openTag.FindAllString(body, -1) {
		if invalid == "" && strings.Contains(tag, ` aria-invalid="true"`) {
			invalid = tag
		}
		if strings.Contains(tag, " autofocus") {
			focused = append(focused, tag)
		}
	}
	switch {
	case len(focused) > 1:
		return fmt.Errorf("%d elements carry autofocus, want one at most: %q", len(focused), focused)
	case invalid != "" && (len(focused) == 0 || focused[0] != invalid):
		return fmt.Errorf("autofocus is on %q, want it on the first invalid field %s", focused, invalid)
	case invalid == "" && len(focused) == 1 && !strings.Contains(focused[0], ` role="alert"`):
		return fmt.Errorf("autofocus is on %s, which is neither an invalid field nor an alert", focused[0])
	case invalid != "" && !describedByError(body, invalid):
		return fmt.Errorf("the focused field %s is not described by its error, so a screen reader names the field and not what is wrong", invalid)
	}
	return nil
}

func describedByError(body, tag string) bool {
	m := describedBy.FindStringSubmatch(tag)
	if m == nil {
		return false
	}
	for id := range strings.FieldsSeq(m[1]) {
		if strings.Contains(body, `<p class="error" id="`+id+`">`) {
			return true
		}
	}
	return false
}

// focus is the opening tag of the element the page focuses as it loads, "" when none.
func focus(body string) string {
	for _, tag := range openTag.FindAllString(body, -1) {
		if strings.Contains(tag, " autofocus") {
			return tag
		}
	}
	return ""
}

// alert is the opening tag of the notice with that title, "" unless the page announces one.
func alert(body, title string) string {
	re := regexp.MustCompile(`(<div class="notice tone-danger" role="alert"[^>]*>)\s*<p class="notice-title">(?:<svg.*?</svg>)?` + regexp.QuoteMeta(title) + `</p>`)
	if m := re.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func TestCheckFocus(t *testing.T) {
	const invalid, second, alert = `<input id="a" aria-invalid="true" aria-describedby="a-help a-err">`, `<input id="b" aria-invalid="true">`, `<div role="alert">`
	const why = `<p class="error" id="a-err">`
	focused := func(tag string) string { return strings.Replace(tag, ">", " autofocus>", 1) }
	tests := []struct {
		name, body string
		ok         bool
	}{
		{"nothing refused", `<input id="a">`, true},
		{"the first invalid field", focused(invalid) + why + second, true},
		{"an alert with no field marked", focused(alert) + `<input id="a">`, true},
		{"no focus on a refusal", invalid + why, false},
		{"the second invalid field", invalid + why + focused(second), false},
		{"two fields", focused(invalid) + why + focused(second), false},
		{"an alert above a marked field", focused(alert) + invalid + why, false},
		{"a field its error does not describe", focused(invalid), false},
		{"a field nothing is wrong with", `<input id="a" autofocus>`, false},
	}
	for _, tt := range tests {
		if err := checkFocus(tt.body); (err == nil) != tt.ok {
			t.Errorf("checkFocus(%s) = %v, want ok %t", tt.name, err, tt.ok)
		}
	}
}

func TestCarriesSecret(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"link token in a query", "/account/reset?token=" + user.LinkPrefix + "abc", true},
		{"key at the start", user.KeyPrefix + "abcdefgh_xyz", true},
		{"key in a cookie value", "v=" + user.KeyPrefix + "abc", true},
		{"prefix inside a random nonce", "/oauth/signin?nonce=Q7" + user.KeyPrefix + "x-Rt9", false},
		{"link prefix after an underscore", "/x?state=a_" + user.LinkPrefix + "b", false},
		{"no prefix", "/account/", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := carriesSecret(tt.in); got != tt.want {
				t.Errorf("carriesSecret(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}
