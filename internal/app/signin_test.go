package app_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
)

// A browser already signed in leaves the sign-in host by what the artifact
// host asks of it: a members page with a code at once, a page with the
// comment layer once the person is asked, and a page that asks nobody for
// the page itself, with no code.
func TestSignInFollowsWhatTheHostAsks(t *testing.T) {
	addr, _, user, key := withMember(t, testConfig(t))
	ctx := t.Context()
	files := []api.FileInput{{Path: "index.html", Content: "<!doctype html><html><body><h1>Page</h1></body></html>"}}
	for _, req := range []api.CreateArtifactRequest{
		{Slug: "team", Visibility: "members", Files: files},
		{Slug: "plans", Visibility: "public", Review: true, Files: files},
		{Slug: "plain", Visibility: "public", Files: files},
	} {
		if _, err := user.Create(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	b := newBrowser(t, addr)
	b.signInWithKey(b.follow(b.get("http://team.localhost/"), "the members page without access"), key)

	signIn := func(host string) (string, response) {
		u := "http://mcp.localhost/oauth/signin?" + url.Values{"host": {host}, "path": {"/notes"}, "nonce": {strings.Repeat("n", 43)}}.Encode()
		return u, b.get(u)
	}
	for _, host := range []string{"team", "team--v1"} {
		u, r := signIn(host)
		if loc := b.follow(r, u); !strings.HasPrefix(loc, "http://"+host+".localhost/.kazari/callback?code=") {
			t.Errorf("GET %s = %q, want the callback with a code", u, loc)
		}
	}
	u, r := signIn("plans")
	if r.status != http.StatusOK || r.header.Get("Location") != "" || !strings.Contains(r.body, `name="confirm"`) {
		t.Errorf("GET %s = %d to %q, want 200 and the page that asks", u, r.status, r.header.Get("Location"))
	}
	for _, host := range []string{"plain", "plain--v1", "nothing"} {
		u, r := signIn(host)
		want := "http://" + host + ".localhost/notes"
		if r.status != http.StatusSeeOther || r.header.Get("Location") != want {
			t.Errorf("GET %s = %d to %q, want 303 to %q", u, r.status, r.header.Get("Location"), want)
		}
	}
}
