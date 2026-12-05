package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/user"
)

// nonceHash is what an artifact host sends for its nonce cookie value.
func nonceHash(nonce string) string {
	h := sha256.Sum256([]byte(nonce))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// browserNonce is the value of the artifact host's nonce cookie: 43
// base64url characters, like the 32 random bytes the gate sets.
const browserNonce = "the-nonce-cookie-of-this-browser-0123456789"

func signInQuery(host, path string) string {
	return signin.PathSignIn + "?" + url.Values{"host": {host}, "path": {path}, "nonce": {nonceHash(browserNonce)}}.Encode()
}

// hostCode checks that resp sends the browser to host's callback and
// returns the code.
func hostCode(t *testing.T, resp *http.Response, host string) string {
	t.Helper()
	loc := location(t, resp)
	if want := host + ".art.test"; loc.Host != want || loc.Path != "/.kazari/callback" {
		t.Fatalf("redirected to %s, want https://%s/.kazari/callback", loc, want)
	}
	code := loc.Query().Get("code")
	if code == "" {
		t.Fatalf("no code in %s", loc)
	}
	return code
}

// signInAt runs a browser sign-in for host, through the identity provider
// unless the browser is signed in already, and returns the code for the
// host.
func (e *env) signInAt(host, path string) string {
	e.t.Helper()
	resp, _ := e.get(signInQuery(host, path))
	loc := location(e.t, resp)
	if loc.Host != "idp.example" {
		return hostCode(e.t, resp, host)
	}
	resp, body := e.get("/oauth/callback?" + url.Values{"code": {"upstream-code"}, "state": {loc.Query().Get("state")}}.Encode())
	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("callback: status %d: %s", resp.StatusCode, body)
	}
	return hostCode(e.t, resp, host)
}

func TestSignInWithIdentityProvider(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := context.Background()
	resp, _ := e.get(signInQuery("demo", "/report?q=1"))
	if loc := location(t, resp); loc.Host != "idp.example" || !strings.HasPrefix(loc.Query().Get("state"), "v.") {
		t.Fatalf("first sign-in went to %s, want the identity provider with a v. state", loc)
	}
	code := e.signInAt("demo", "/report?q=1")

	v, err := e.signin.Redeem(ctx, code, "demo", browserNonce)
	if err != nil {
		t.Fatal(err)
	}
	if v.Path != "/report?q=1" || !v.ExpiresAt.Equal(t0.Add(signin.DefaultSessionTTL)) || v.Token == "" {
		t.Fatalf("view = %+v", v)
	}
	if got, err := e.signin.Viewer(ctx, "demo", v.Token); err != nil || got != "alice" {
		t.Fatalf("Viewer(demo) = %q, %v; want alice", got, err)
	}
	// The view session is for demo only.
	for _, host := range []string{"other", "demo--v2"} {
		if _, err := e.signin.Viewer(ctx, host, v.Token); !errors.Is(err, signin.ErrNotFound) {
			t.Errorf("Viewer(%s) with demo's token = %v, want ErrNotFound", host, err)
		}
	}
	if _, err := e.signin.Redeem(ctx, code, "demo", browserNonce); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("second Redeem = %v, want ErrNotFound", err)
	}
	if ev := e.rec.actions(signin.ActionSignIn); len(ev) != 1 || ev[0].Actor != "alice" || ev[0].Details["via"] != "oidc" {
		t.Fatalf("sign-in audit = %+v", ev)
	}

	// The next host signs in silently, from the session on the MCP host.
	resp, body := e.get(signInQuery("other", "/"))
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("second host: status %d: %s", resp.StatusCode, body)
	}
	v2, err := e.signin.Redeem(ctx, hostCode(t, resp, "other"), "other", browserNonce)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.signin.Viewer(ctx, "other", v2.Token); err != nil || got != "alice" {
		t.Fatalf("Viewer(other) = %q, %v", got, err)
	}

	// A host ends its own view session and no more: not with another
	// host's token, and not the sign-in or the other host's view session.
	if err := e.signin.EndView(ctx, "demo", v2.Token); err != nil {
		t.Fatal(err)
	}
	if got, err := e.signin.Viewer(ctx, "other", v2.Token); err != nil || got != "alice" {
		t.Fatalf("Viewer(other) after EndView on demo with its token = %q, %v", got, err)
	}
	if err := e.signin.EndView(ctx, "other", v2.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := e.signin.Viewer(ctx, "other", v2.Token); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("Viewer(other) after EndView = %v", err)
	}
	if got, err := e.signin.Viewer(ctx, "demo", v.Token); err != nil || got != "alice" {
		t.Fatalf("Viewer(demo) after EndView on other = %q, %v", got, err)
	}
	resp, _ = e.get(signInQuery("other", "/"))
	v3, err := e.signin.Redeem(ctx, hostCode(t, resp, "other"), "other", browserNonce)
	if err != nil {
		t.Fatalf("the sign-in did not survive EndView: %v", err)
	}
	if err := e.signin.EndView(ctx, "demo", "unknown"); err != nil {
		t.Fatalf("EndView of an unknown token = %v", err)
	}

	// The page changes nothing; its form, from this server, ends the
	// sign-in everywhere. From an artifact host it is refused.
	resp, body = e.get(signin.PathSignOut)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `action="/oauth/signout"`) || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("sign-out page: status %d, %q", resp.StatusCode, body)
	}
	post := func(header http.Header) int {
		req, err := http.NewRequest(http.MethodPost, e.url(signin.PathSignOut), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = header
		resp, _ := e.do(req)
		return resp.StatusCode
	}
	for name, header := range map[string]http.Header{
		"sibling origin":    {"Origin": {"https://demo.art.test"}, "Sec-Fetch-Site": {"same-site"}},
		"sandboxed sibling": {"Origin": {"null"}, "Sec-Fetch-Site": {"same-site"}},
	} {
		if got := post(header); got != http.StatusForbidden {
			t.Fatalf("%s: status %d", name, got)
		}
		if _, err := e.signin.Viewer(ctx, "demo", v.Token); err != nil {
			t.Fatalf("%s ended the sign-in: %v", name, err)
		}
	}
	if got := post(http.Header{"Origin": {"null"}, "Sec-Fetch-Site": {"same-origin"}}); got != http.StatusOK {
		t.Fatalf("sign-out: status %d", got)
	}
	for host, tok := range map[string]string{"demo": v.Token, "other": v3.Token} {
		if _, err := e.signin.Viewer(ctx, host, tok); !errors.Is(err, signin.ErrNotFound) {
			t.Errorf("Viewer(%s) after sign-out = %v", host, err)
		}
	}
	resp, _ = e.get(signInQuery("demo", "/"))
	if loc := location(t, resp); loc.Host != "idp.example" {
		t.Fatalf("after sign-out the sign-in went to %s, want the identity provider", loc)
	}
	if _, body = e.get(signin.PathSignOut); !strings.Contains(body, "Not signed in") || strings.Contains(body, "<form") {
		t.Fatalf("sign-out page after sign-out: %q", body)
	}
	if got := post(http.Header{"Origin": {e.url("")}}); got != http.StatusOK {
		t.Fatalf("second sign-out: status %d", got)
	}
}

// The identity provider may send a browser back without asking the person,
// so a host that anyone may read is confirmed after it too.
func TestIdentityProviderSignInConfirmsHostThatAsksNobody(t *testing.T) {
	e := newEnv(t, envOptions{})
	resp, _ := e.get(signInQuery("open", "/"))
	state := location(t, resp).Query().Get("state")
	resp, body := e.get("/oauth/callback?" + url.Values{"code": {"upstream-code"}, "state": {state}}.Encode())
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Location") != "" || !strings.Contains(body, `name="`+signin.ParamConfirm+`"`) {
		t.Fatalf("callback for open = %d to %q, want 200 and the confirmation page: %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	resp, _ = e.signInForm(url.Values{signin.ParamConfirm: {"1"}, "host": {"open"}, "path": {"/"}, "nonce": {nonceHash(browserNonce)}})
	hostCode(t, resp, "open")
}

// A host that asks nobody to sign in gets no code by any way there: the
// browser goes to the page instead.
func TestSignInSendsNoCodeToHostThatAsksNobody(t *testing.T) {
	e := newEnv(t, envOptions{})
	want := "https://plain.art.test/notes?q=1"
	toPage := func(what string, resp *http.Response, body string) {
		t.Helper()
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != want {
			t.Errorf("%s = %d to %q, want 303 to %q: %s", what, resp.StatusCode, resp.Header.Get("Location"), want, body)
		}
	}

	resp, _ := e.get(signInQuery("plain", "/notes?q=1"))
	state := location(t, resp).Query().Get("state")
	resp, body := e.get("/oauth/callback?" + url.Values{"code": {"upstream-code"}, "state": {state}}.Encode())
	toPage("identity provider callback for plain", resp, body)

	resp, body = e.get(signInQuery("plain", "/notes?q=1"))
	toPage("GET "+signInQuery("plain", "/notes?q=1")+" signed in", resp, body)

	resp, body = e.signInForm(url.Values{signin.ParamConfirm: {"1"}, "host": {"plain"}, "path": {"/notes?q=1"}, "nonce": {nonceHash(browserNonce)}})
	toPage("confirmation for plain", resp, body)

	resp, _ = e.get(signInQuery("demo", "/"))
	hostCode(t, resp, "demo")
}

func TestRedeemChecks(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := context.Background()
	tests := []struct {
		name, host, nonce string
		wait              time.Duration
	}{
		{"another host", "other", browserNonce, 0},
		{"another browser's nonce", "demo", "someone-else", 0},
		{"no nonce", "demo", "", 0},
		{"expired code", "demo", browserNonce, signin.DefaultViewCodeTTL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code := e.signInAt("demo", "/")
			e.clock.Advance(tt.wait)
			if _, err := e.signin.Redeem(ctx, code, tt.host, tt.nonce); !errors.Is(err, signin.ErrNotFound) {
				t.Fatalf("Redeem = %v, want ErrNotFound", err)
			}
			// A failed redemption uses the code up.
			if _, err := e.signin.Redeem(ctx, code, "demo", browserNonce); !errors.Is(err, signin.ErrNotFound) {
				t.Fatalf("Redeem after a failure = %v, want ErrNotFound", err)
			}
		})
	}
	if _, err := e.signin.Redeem(ctx, "short", "demo", browserNonce); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("Redeem of a malformed code = %v", err)
	}
}

// A member who asks for a code bound to the hash of an empty nonce must
// not be able to hand its callback URL to a browser that has no nonce
// cookie and so sign that browser in as the member.
func TestRedeemRefusesEmptyNonce(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := context.Background()
	e.signInAt("demo", "/") // the member's browser has a session
	for _, nonce := range []string{"", "short", strings.Repeat("!", 43)} {
		resp, body := e.get(signin.PathSignIn + "?" + url.Values{"host": {"demo"}, "path": {"/"}, "nonce": {nonceHash(nonce)}}.Encode())
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("sign-in for nonce %q: status %d: %s", nonce, resp.StatusCode, body)
		}
		if _, err := e.signin.Redeem(ctx, hostCode(t, resp, "demo"), "demo", nonce); !errors.Is(err, signin.ErrNotFound) {
			t.Fatalf("Redeem with nonce %q = %v, want ErrNotFound", nonce, err)
		}
	}
}

func TestSignInRejectsBadTargets(t *testing.T) {
	e := newEnv(t, envOptions{})
	for _, q := range []url.Values{
		{"host": {"api"}, "path": {"/"}, "nonce": {nonceHash("n")}},
		{"host": {"evil.example"}, "path": {"/"}, "nonce": {nonceHash("n")}},
		{"host": {"demo"}, "path": {"/"}, "nonce": {"short"}},
		{"host": {"demo"}, "path": {"/"}},
	} {
		resp, body := e.get(signin.PathSignIn + "?" + q.Encode())
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Invalid sign-in link") {
			t.Errorf("%v: status %d: %s", q, resp.StatusCode, body)
		}
	}
}

func TestReturnPath(t *testing.T) {
	for in, want := range map[string]string{
		"/report?q=1":                   "/report?q=1",
		"/":                             "/",
		"":                              "/",
		"report":                        "/",
		"//evil.example/x":              "/",
		"/\\evil.example":               "/",
		"https://evil.example/":         "/",
		"/a\r\nSet-Cookie: x=1":         "/",
		"/x/../\\evil.example/":         "/",
		"/a\\b":                         "/",
		"/a/../b":                       "/a/../b",
		"/" + strings.Repeat("a", 3000): "/",
	} {
		if got := signin.ReturnPath(in); got != want {
			t.Errorf("ReturnPath(%q) = %q, want %q", in, got, want)
		}
	}
	// An unsafe path is stored as "/", so the host returns to its root.
	e := newEnv(t, envOptions{})
	v, err := e.signin.Redeem(context.Background(), e.signInAt("demo", "//evil.example/"), "demo", browserNonce)
	if err != nil {
		t.Fatal(err)
	}
	if v.Path != "/" {
		t.Fatalf("Path = %q, want /", v.Path)
	}
}

// The callback completes only in the browser that started the sign-in, so
// an attacker cannot hand a victim a callback URL for the attacker's own
// identity-provider sign-in.
func TestSignInCallbackBoundToBrowser(t *testing.T) {
	e := newEnv(t, envOptions{})
	resp, _ := e.get(signInQuery("demo", "/"))
	state := location(t, resp).Query().Get("state")

	e.jar, _ = cookiejar.New(nil) // another browser
	e.client.Jar = e.jar
	resp, body := e.get("/oauth/callback?" + url.Values{"code": {"upstream-code"}, "state": {state}}.Encode())
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "does not belong to this browser") {
		t.Fatalf("callback in another browser: status %d: %s", resp.StatusCode, body)
	}
}

// Several tabs signing in at once each complete, and a sign-in completes
// only once.
func TestSignInParallelTabs(t *testing.T) {
	e := newEnv(t, envOptions{})
	var states []string
	for _, host := range []string{"demo", "other"} {
		resp, _ := e.get(signInQuery(host, "/"))
		states = append(states, location(t, resp).Query().Get("state"))
	}
	for i, host := range []string{"demo", "other"} {
		resp, body := e.get("/oauth/callback?" + url.Values{"code": {"upstream-code"}, "state": {states[i]}}.Encode())
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("callback %d: status %d: %s", i, resp.StatusCode, body)
		}
		if _, err := e.signin.Redeem(context.Background(), hostCode(t, resp, host), host, browserNonce); err != nil {
			t.Fatalf("Redeem for %s: %v", host, err)
		}
	}
	resp, body := e.get("/oauth/callback?" + url.Values{"code": {"upstream-code"}, "state": {states[0]}}.Encode())
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Sign-in expired") {
		t.Fatalf("replayed callback: status %d: %s", resp.StatusCode, body)
	}
}

func TestSignInNotAdmitted(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.idp.setIdentity(auth.Identity{Issuer: "https://idp.example", Subject: "m", Email: "mallory@elsewhere.example", EmailVerified: true})
	resp, _ := e.get(signInQuery("demo", "/"))
	state := location(t, resp).Query().Get("state")
	resp, body := e.get("/oauth/callback?" + url.Values{"code": {"upstream-code"}, "state": {state}}.Encode())
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "No access") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if len(e.rec.actions(signin.ActionSignIn)) != 0 {
		t.Fatal("a refused person was signed in")
	}
}

func TestSignInIdentityProviderError(t *testing.T) {
	e := newEnv(t, envOptions{})
	resp, _ := e.get(signInQuery("demo", "/"))
	state := location(t, resp).Query().Get("state")
	resp, body := e.get("/oauth/callback?" + url.Values{"error": {"access_denied"}, "state": {state}}.Encode())
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Sign-in failed") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
}

func TestViewSessionEnds(t *testing.T) {
	ctx := context.Background()
	t.Run("expiry", func(t *testing.T) {
		e := newEnv(t, envOptions{})
		v, err := e.signin.Redeem(ctx, e.signInAt("demo", "/"), "demo", browserNonce)
		if err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(signin.DefaultSessionTTL - time.Second)
		if _, err := e.signin.Viewer(ctx, "demo", v.Token); err != nil {
			t.Fatalf("before expiry: %v", err)
		}
		e.clock.Advance(time.Second)
		if _, err := e.signin.Viewer(ctx, "demo", v.Token); !errors.Is(err, signin.ErrNotFound) {
			t.Fatalf("after expiry: %v", err)
		}
		resp, _ := e.get(signInQuery("demo", "/"))
		if loc := location(t, resp); loc.Host != "idp.example" {
			t.Fatalf("an expired session signed in silently: %s", loc)
		}
	})
	t.Run("disabled user", func(t *testing.T) {
		e := newEnv(t, envOptions{})
		v, err := e.signin.Redeem(ctx, e.signInAt("demo", "/"), "demo", browserNonce)
		if err != nil {
			t.Fatal(err)
		}
		disable := true
		if _, err := e.users.UpdateUser(ctx, "alice", user.UpdateUserRequest{Disabled: &disable}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.signin.Viewer(ctx, "demo", v.Token); !errors.Is(err, signin.ErrNotFound) {
			t.Fatalf("Viewer for a disabled user = %v", err)
		}
		// Enabling the user again does not bring the session back.
		enable := false
		if _, err := e.users.UpdateUser(ctx, "alice", user.UpdateUserRequest{Disabled: &enable}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.signin.Viewer(ctx, "demo", v.Token); !errors.Is(err, signin.ErrNotFound) {
			t.Fatalf("Viewer after re-enabling = %v", err)
		}
	})
}

// signInTabs opens the sign-in step for each host before any finishes, as
// tabs of one browser do, then finishes each and returns its view token. A
// key signs in on the form, no key at the identity provider. beforeFinish,
// if set, runs before each finish.
func (e *env) signInTabs(key string, beforeFinish func(), hosts ...string) []string {
	e.t.Helper()
	states := make([]string, len(hosts))
	for i, host := range hosts {
		resp, _ := e.get(signInQuery(host, "/"))
		if key == "" {
			states[i] = location(e.t, resp).Query().Get("state")
		}
	}
	tokens := make([]string, len(hosts))
	for i, host := range hosts {
		if beforeFinish != nil {
			beforeFinish()
		}
		var (
			resp *http.Response
			body string
		)
		if key != "" {
			resp, body = e.keySignIn(host, key, nil)
		} else {
			resp, body = e.get("/oauth/callback?" + url.Values{"code": {"upstream-code"}, "state": {states[i]}}.Encode())
		}
		if resp.StatusCode != http.StatusFound {
			e.t.Fatalf("finishing %s: status %d: %s", host, resp.StatusCode, body)
		}
		v, err := e.signin.Redeem(context.Background(), hostCode(e.t, resp, host), host, browserNonce)
		if err != nil {
			e.t.Fatalf("Redeem for %s: %v", host, err)
		}
		tokens[i] = v.Token
	}
	return tokens
}

// signOut presses the button on the sign-out page, as the browser would.
func (e *env) signOut() {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.url(signin.PathSignOut), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Origin", e.srv.URL)
	if resp, body := e.do(req); resp.StatusCode != http.StatusOK {
		e.t.Fatalf("sign-out: status %d: %s", resp.StatusCode, body)
	}
}

// wantSignedOut checks that no view of hosts still works and that the
// sign-in host asks the browser to sign in again.
func (e *env) wantSignedOut(hosts, tokens []string) {
	e.t.Helper()
	for i, host := range hosts {
		if who, err := e.signin.Viewer(context.Background(), host, tokens[i]); !errors.Is(err, signin.ErrNotFound) {
			e.t.Errorf("view on %s after sign-out: Viewer = %q, %v", host, who, err)
		}
		resp, body := e.get(signInQuery(host, "/"))
		if resp.StatusCode == http.StatusOK && strings.Contains(body, `name="api_key"`) {
			continue
		}
		if loc := location(e.t, resp); loc.Host != "idp.example" {
			e.t.Errorf("%s reopened with no prompt after sign-out: %s", host, loc)
		}
	}
}

// Sign-out ends every sign-in of the browser, not only the one its session
// cookie names, even when a tab finished before the other's session cookie
// reached it.
func TestSignOutEndsParallelSignIns(t *testing.T) {
	ctx := context.Background()
	hosts := []string{"demo", "other"}
	for _, viaKey := range []bool{false, true} {
		for _, racing := range []bool{false, true} {
			t.Run(fmt.Sprintf("key=%t/racing=%t", viaKey, racing), func(t *testing.T) {
				e := newEnv(t, envOptions{noIDP: viaKey})
				key := ""
				if viaKey {
					if _, err := e.users.CreateUser(ctx, user.CreateUserRequest{Handle: "bob"}); err != nil {
						t.Fatal(err)
					}
					var err error
					if _, key, err = e.users.IssueKey(ctx, user.IssueKeyRequest{Handle: "bob", Scopes: []string{auth.ScopeRead}}); err != nil {
						t.Fatal(err)
					}
				}
				var finish func()
				if racing {
					// Each finish carries only what the browser held
					// before the first one answered.
					var held []*http.Cookie
					base, _ := url.Parse(e.srv.URL)
					finish = func() {
						if held == nil {
							held = e.jar.Cookies(base)
						}
						e.jar, _ = cookiejar.New(nil)
						e.jar.SetCookies(base, held)
						e.client.Jar = e.jar
					}
				}
				tokens := e.signInTabs(key, finish, hosts...)
				e.signOut()
				e.wantSignedOut(hosts, tokens)
			})
		}
	}
}

// Sign-out says it ends the sign-in in this browser, so a second person who
// signed in there goes with the first.
func TestSignOutEndsEverySignInOfTheBrowser(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, envOptions{noIDP: true})
	hosts := []string{"demo", "other"}
	tokens := make([]string, len(hosts))
	for i, handle := range []string{"bob", "carol"} {
		if _, err := e.users.CreateUser(ctx, user.CreateUserRequest{Handle: handle}); err != nil {
			t.Fatal(err)
		}
		_, key, err := e.users.IssueKey(ctx, user.IssueKeyRequest{Handle: handle, Scopes: []string{auth.ScopeRead}})
		if err != nil {
			t.Fatal(err)
		}
		resp, _ := e.keySignIn(hosts[i], key, nil)
		v, err := e.signin.Redeem(ctx, hostCode(t, resp, hosts[i]), hosts[i], browserNonce)
		if err != nil {
			t.Fatal(err)
		}
		tokens[i] = v.Token
	}
	e.signOut()
	e.wantSignedOut(hosts, tokens)
}

// The same person signed in on a second browser stays signed in there.
func TestSignOutLeavesOtherBrowsers(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, envOptions{})
	first, err := e.signin.Redeem(ctx, e.signInAt("demo", "/"), "demo", browserNonce)
	if err != nil {
		t.Fatal(err)
	}
	firstJar := e.jar
	e.jar, _ = cookiejar.New(nil) // another browser
	e.client.Jar = e.jar
	second, err := e.signin.Redeem(ctx, e.signInAt("demo", "/"), "demo", browserNonce)
	if err != nil {
		t.Fatal(err)
	}
	secondJar := e.jar
	e.jar, e.client.Jar = firstJar, firstJar
	e.signOut()
	if _, err := e.signin.Viewer(ctx, "demo", first.Token); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("view in the browser that signed out: %v", err)
	}
	e.jar, e.client.Jar = secondJar, secondJar
	if who, err := e.signin.Viewer(ctx, "demo", second.Token); err != nil || who != "alice" {
		t.Fatalf("view in the other browser: Viewer = %q, %v", who, err)
	}
	resp, _ := e.get(signInQuery("other", "/"))
	hostCode(t, resp, "other")
}

// keySignIn posts the API-key sign-in form as the browser would.
func (e *env) keySignIn(host, key string, header http.Header) (*http.Response, string) {
	e.t.Helper()
	v := url.Values{"host": {host}, "path": {"/"}, "nonce": {nonceHash(browserNonce)}, "api_key": {key}}
	req, err := http.NewRequest(http.MethodPost, e.url(signin.PathSignIn), strings.NewReader(v.Encode()))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	maps.Copy(req.Header, header)
	return e.do(req)
}

func TestSignInWithAPIKey(t *testing.T) {
	e := newEnv(t, envOptions{noIDP: true})
	ctx := context.Background()
	if _, err := e.users.CreateUser(ctx, user.CreateUserRequest{Handle: "bob"}); err != nil {
		t.Fatal(err)
	}
	k, key, err := e.users.IssueKey(ctx, user.IssueKeyRequest{Handle: "bob", Label: "laptop", Scopes: []string{auth.ScopeRead}})
	if err != nil {
		t.Fatal(err)
	}
	_, writeOnly, err := e.users.IssueKey(ctx, user.IssueKeyRequest{Handle: "bob", Label: "ci", Scopes: []string{auth.ScopeWrite}})
	if err != nil {
		t.Fatal(err)
	}

	resp, body := e.get(signInQuery("demo", "/"))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="api_key"`) || !strings.Contains(body, "https://demo.art.test") {
		t.Fatalf("sign-in page: status %d: %s", resp.StatusCode, body)
	}
	// The form's redirect goes to the artifact host, so form-action allows it.
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "https://demo.art.test") {
		t.Fatalf("CSP %q does not allow the redirect to the artifact host", csp)
	}

	for name, bad := range map[string]string{"wrong key": "kzk_nope", "key without read": writeOnly} {
		resp, body = e.keySignIn("demo", bad, nil)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "was not accepted") {
			t.Errorf("%s: status %d: %s", name, resp.StatusCode, body)
		}
	}
	resp, body = e.keySignIn("demo", key, http.Header{"Origin": {"https://evil.art.test"}})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Request rejected") {
		t.Fatalf("form from another origin: status %d: %s", resp.StatusCode, body)
	}

	resp, body = e.keySignIn("demo", key, nil)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("sign-in: status %d: %s", resp.StatusCode, body)
	}
	v, err := e.signin.Redeem(ctx, hostCode(t, resp, "demo"), "demo", browserNonce)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.signin.Viewer(ctx, "demo", v.Token); err != nil || got != "bob" {
		t.Fatalf("Viewer = %q, %v; want bob", got, err)
	}
	if ev := e.rec.actions(signin.ActionSignIn); len(ev) != 1 || ev[0].Details["key_prefix"] != k.Prefix {
		t.Fatalf("sign-in audit = %+v", ev)
	}

	// The session lives only as long as the key.
	if err := e.users.RevokeKey(ctx, user.KeyRef{Handle: "bob", Prefix: k.Prefix}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.signin.Viewer(ctx, "demo", v.Token); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("Viewer after the key was revoked = %v", err)
	}
	resp, _ = e.get(signInQuery("other", "/"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a session of a revoked key signed in silently: status %d", resp.StatusCode)
	}
}

// A session opened with an expiring key ends with the key.
func TestSignInWithExpiringKey(t *testing.T) {
	e := newEnv(t, envOptions{noIDP: true})
	ctx := context.Background()
	if _, err := e.users.CreateUser(ctx, user.CreateUserRequest{Handle: "bob"}); err != nil {
		t.Fatal(err)
	}
	_, key, err := e.users.IssueKey(ctx, user.IssueKeyRequest{Handle: "bob", Scopes: []string{auth.ScopeRead}, ExpiresIn: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	resp, _ := e.keySignIn("demo", key, nil)
	v, err := e.signin.Redeem(ctx, hostCode(t, resp, "demo"), "demo", browserNonce)
	if err != nil {
		t.Fatal(err)
	}
	if !v.ExpiresAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("ExpiresAt = %v, want the key's expiry", v.ExpiresAt)
	}
}

// With an identity provider the API-key form is refused.
func TestSignInKeyFormNeedsNoIdentityProvider(t *testing.T) {
	e := newEnv(t, envOptions{})
	resp, body := e.keySignIn("demo", "kzk_whatever", nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Sign-in required") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
}

func TestSignInIdentityProviderUnavailable(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.idp.setDown(errors.New("discovery: connection refused"))
	client := e.register("http://127.0.0.1:9999/cb")
	for _, path := range []string{
		signInQuery("demo", "/"),
		"/oauth/authorize?" + authorizeParams(client, "http://127.0.0.1:9999/cb", "", newPKCE("abc")).Encode(),
	} {
		resp, body := e.get(path)
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Sign-in is temporarily unavailable") ||
			resp.Header.Get("Retry-After") == "" {
			t.Errorf("GET %s with the provider down = %d, Retry-After %q: %s", path, resp.StatusCode, resp.Header.Get("Retry-After"), body)
		}
	}
	e.idp.setDown(nil)
	resp, _ := e.get(signInQuery("demo", "/"))
	if loc := location(t, resp); loc.Host != "idp.example" {
		t.Errorf("sign-in with the provider back went to %s, want the identity provider", loc)
	}
}
