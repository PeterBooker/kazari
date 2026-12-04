package app_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/auth"
)

// signInWithKey takes a browser that was sent to sign in through the API-key form
// and back to the host it came from, and returns where the callback sends
// it.
func (b *browser) signInWithKey(signIn, key string) string {
	b.t.Helper()
	u, err := url.Parse(signIn)
	if err != nil {
		b.t.Fatal(err)
	}
	q := u.Query()
	callback := b.follow(b.send(http.MethodPost, "http://mcp.localhost/oauth/signin", url.Values{
		"host": {q.Get("host")}, "path": {q.Get("path")}, "nonce": {q.Get("nonce")}, "api_key": {key},
	}, http.Header{"Origin": {"http://mcp.localhost"}}), "API-key sign-in")
	if want := "http://" + q.Get("host") + ".localhost/.kazari/callback?code="; !strings.HasPrefix(callback, want) {
		b.t.Fatalf("callback = %s, want it to start %s", callback, want)
	}
	return b.follow(b.get(callback), "callback")
}

// The review host of a public page: nobody opens it without a name, a
// member signs in to it as to any gated host, a guest opens it with a share
// link that carries the right to comment and with no other, and a key not
// at all. A staged version's review host opens for the link that names it.
func TestReviewHostEndToEnd(t *testing.T) {
	in := start(t, testConfig(t))
	addr := in.app.Addrs().HTTP
	ctx := context.Background()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	if _, err := admin.CreateUser(ctx, api.CreateUserRequest{Handle: "peter"}); err != nil {
		t.Fatal(err)
	}
	issued, err := admin.IssueKey(ctx, "peter", api.IssueKeyRequest{Label: "browser"})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := admin.IssueKey(ctx, "peter", api.IssueKeyRequest{Label: "screenshots", Scopes: []string{auth.ScopeRead}})
	if err != nil {
		t.Fatal(err)
	}
	user := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: client(addr)})
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "plans", Metadata: map[string]string{"kazari.indexable": "true"},
		Files: []api.FileInput{{Path: "index.html", Content: "plans v1"}, {Path: "_headers", Content: "/*\n  Cache-Control: public, max-age=600\n  Access-Control-Allow-Origin: *\n"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := user.Update(ctx, "plans", api.UpdateArtifactRequest{Stage: true, Files: []api.FileInput{{Path: "index.html", Content: "plans v2, staged"}}}); err != nil {
		t.Fatal(err)
	}

	// The page itself is public and cached as its _headers file says.
	page := get(t, client(addr), "http://plans.localhost/")
	if page.status != http.StatusOK || page.body != "plans v1" || page.header.Get("Cache-Control") != "public, max-age=600" {
		t.Fatalf("the public page: %d %q, Cache-Control %q", page.status, page.body, page.header.Get("Cache-Control"))
	}

	// Its review host answers nobody without a name.
	anon := get(t, client(addr), "http://plans--review.localhost/")
	wantStatus(t, anon, http.StatusUnauthorized, "anonymous fetch of the review host")
	if strings.Contains(anon.body, "plans v1") || anon.header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("the 401 of the review host: body %q, headers %v", anon.body, anon.header)
	}
	withKey := do(t, client(addr), http.MethodGet, "http://plans--review.localhost/", reader.Key, "")
	wantStatus(t, withKey, http.StatusForbidden, "a read-only key on the review host")
	if !strings.Contains(withKey.body, "A review address opens in a browser") {
		t.Errorf("the refusal of a key = %q", withKey.body)
	}
	if ok := do(t, client(addr), http.MethodGet, "http://plans.localhost/", reader.Key, ""); ok.status != http.StatusOK {
		t.Errorf("the same key on the page's own host: status %d, want 200", ok.status)
	}

	// A member signs in to it, as to a version host of a members page.
	b := newBrowser(t, addr)
	signIn := b.follow(b.get("http://plans--review.localhost/?from=mail"), "navigation to the review host")
	if u, _ := url.Parse(signIn); u.Query().Get("host") != "plans--review" {
		t.Fatalf("sign-in URL = %s, want one for the host plans--review", signIn)
	}
	if back := b.signInWithKey(signIn, issued.Key); back != "/?from=mail" {
		t.Fatalf("the callback returned to %q", back)
	}
	reviewed := b.get("http://plans--review.localhost/")
	wantStatus(t, reviewed, http.StatusOK, "a member on the review host")
	for name, want := range map[string]string{
		"Cache-Control": "private, no-cache", "X-Robots-Tag": "noindex", "Cross-Origin-Resource-Policy": "same-origin",
		"Cross-Origin-Opener-Policy": "same-origin", "Access-Control-Allow-Origin": "", "Link": "",
	} {
		if got := reviewed.header.Get(name); got != want {
			t.Errorf("the review host answers %s: %q, want %q", name, got, want)
		}
	}
	if !strings.HasPrefix(reviewed.body, "plans v1") {
		t.Errorf("the review host serves %q, want the published version", reviewed.body)
	}
	// The staged version's review host, by the session on the MCP host.
	b.follow(b.get(b.follow(b.get(b.follow(b.get("http://plans--v2--review.localhost/"), "staged review host")), "silent sign-in")), "callback")
	if staged := b.get("http://plans--v2--review.localhost/"); staged.status != http.StatusOK || !strings.HasPrefix(staged.body, "plans v2, staged") {
		t.Errorf("a member on the review host of the staged version: %d %q", staged.status, staged.body)
	}

	// A share link without the right to comment opens the page, never its
	// review host.
	plain, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Label: "reader"})
	if err != nil {
		t.Fatal(err)
	}
	outsider := newBrowser(t, addr)
	refused := outsider.get(strings.Replace(plain.URL, "http://plans.", "http://plans--review.", 1))
	wantStatus(t, refused, http.StatusForbidden, "a plain share link on the review host")
	if !strings.Contains(refused.body, "Not a link for comments") {
		t.Errorf("the refusal of a plain link = %q", truncate(refused.body))
	}
	wantStatus(t, outsider.get("http://plans--review.localhost/"), http.StatusFound, "the review host after a refused link")

	// One with the right opens it, for a guest who never signed in.
	commenting, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Label: "Acme", Comment: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(commenting.URL, "http://plans--review.localhost/.kazari/share?token=") {
		t.Fatalf("a comment link's URL = %q, want the review address", commenting.URL)
	}
	guest := newBrowser(t, addr)
	if back := guest.follow(guest.get(commenting.URL), "comment link"); back != "/" {
		t.Fatalf("the comment link returned to %q", back)
	}
	if got := guest.get("http://plans--review.localhost/"); got.status != http.StatusOK || !strings.HasPrefix(got.body, "plans v1") {
		t.Fatalf("a guest on the review host: %d %q", got.status, got.body)
	}
	// It names no version, so the staged one stays shut.
	wantStatus(t, guest.get(strings.Replace(commenting.URL, "plans--review", "plans--v2--review", 1)), http.StatusForbidden,
		"a comment link on the review host of a staged version it does not name")

	// A link that names the staged version opens its review host and its
	// version host.
	preview, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Label: "Acme preview", Comment: true, Version: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(preview.URL, "http://plans--v2--review.localhost/.kazari/share?token=") {
		t.Fatalf("a comment link for version 2: URL %q", preview.URL)
	}
	client2 := newBrowser(t, addr)
	client2.follow(client2.get(preview.URL), "preview link")
	if got := client2.get("http://plans--v2--review.localhost/"); got.status != http.StatusOK || !strings.HasPrefix(got.body, "plans v2, staged") {
		t.Fatalf("the guest of a preview link on the staged review host: %d %q", got.status, got.body)
	}
	client2.follow(client2.get(strings.Replace(preview.URL, "plans--v2--review", "plans--v2", 1)), "preview link on the version host")
	if got := client2.get("http://plans--v2.localhost/"); got.status != http.StatusOK || got.body != "plans v2, staged" {
		t.Fatalf("the guest of a preview link on the staged version host: %d %q", got.status, got.body)
	}

	// Revoking ends the guest's access.
	if err := user.RevokeShareLink(ctx, "plans", commenting.ShareLink.Prefix); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, guest.get("http://plans--review.localhost/"), http.StatusFound, "the guest after the link was revoked")
}

// With review off there are no review hosts, and no link carries the right
// to comment.
func TestReviewOff(t *testing.T) {
	cfg := testConfig(t)
	cfg.Review.Enabled = false
	in := start(t, cfg)
	addr := in.app.Addrs().HTTP
	ctx := context.Background()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	if _, err := admin.CreateUser(ctx, api.CreateUserRequest{Handle: "peter"}); err != nil {
		t.Fatal(err)
	}
	issued, err := admin.IssueKey(ctx, "peter", api.IssueKeyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	user := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: client(addr)})
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "plans", Files: []api.FileInput{{Path: "index.html", Content: "plans"}}}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, newBrowser(t, addr).get("http://plans--review.localhost/"), http.StatusNotFound, "a review host with review off")
	wantStatus(t, get(t, client(addr), "http://plans.localhost/"), http.StatusOK, "the page with review off")
	if _, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Comment: true}); !apiclient.IsCode(err, api.CodeInvalidArgument) {
		t.Errorf("a comment link with review off: %v, want invalid_argument", err)
	}
	if _, err := user.ListComments(ctx, "plans", apiclient.CommentParams{}); !apiclient.IsCode(err, api.CodeReviewDisabled) {
		t.Errorf("listing comments with review off: %v, want review_disabled", err)
	}
}
