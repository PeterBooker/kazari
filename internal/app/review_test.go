package app_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/config"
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

// withMember starts an instance with a member, peter, and returns its
// address, the admin API's client, peter's client and his key.
func withMember(t *testing.T, cfg config.Config) (addr string, admin, user *apiclient.Client, key string) {
	t.Helper()
	addr = start(t, cfg).app.Addrs().HTTP
	admin = apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	if _, err := admin.CreateUser(t.Context(), api.CreateUserRequest{Handle: "peter"}); err != nil {
		t.Fatal(err)
	}
	issued, err := admin.IssueKey(t.Context(), "peter", api.IssueKeyRequest{Label: "browser"})
	if err != nil {
		t.Fatal(err)
	}
	return addr, admin, apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: client(addr)}), issued.Key
}

// reviewScript is the tag a page made from index.html gains under review.
const reviewScript = `<script src="/.kazari/review.js" defer data-kazari-file="index.html"></script>`

// underReview is page as its host serves it with review on.
func underReview(page string) string {
	return strings.Replace(page, "</body>", reviewScript+"</body>", 1)
}

// errorMessage is the message of a refusal by the comment layer's
// endpoints, which answer in the shape of the API's errors.
func errorMessage(t *testing.T, r response, status int, what string) string {
	t.Helper()
	return decode[api.ErrorResponse](t, r, status, what).Error.Message
}

// Review is a switch of the artifact. Off, its pages are the files and the
// layer's addresses are not there. On, a public page carries the layer on
// its own hosts for anyone: a visitor is a guest who types a name, each
// browser its own, a member signs in from the page, and a key is refused.
func TestReviewSwitchEndToEnd(t *testing.T) {
	addr, admin, user, key := withMember(t, testConfig(t))
	ctx := t.Context()
	reader, err := admin.IssueKey(ctx, "peter", api.IssueKeyRequest{Label: "screenshots", Scopes: []string{auth.ScopeRead}})
	if err != nil {
		t.Fatal(err)
	}
	const page = "<!doctype html><html><body><h1>Plans</h1><p>Team plan, billed yearly.</p></body></html>"
	created, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "plans", Files: []api.FileInput{{Path: "index.html", Content: page}}})
	if err != nil {
		t.Fatal(err)
	}
	if created.Artifact.Review {
		t.Errorf("a new artifact has review on, want off until it is asked for")
	}
	const host = "http://plans.localhost"
	layer := []string{"/.kazari/review.js", "/.kazari/review.css", "/.kazari/review/me", "/.kazari/review/threads", "/.kazari/review/signin?path=/x"}

	// Off: the page is the file, and nothing of the layer is there.
	plain := get(t, client(addr), host+"/")
	if plain.status != http.StatusOK || plain.body != page {
		t.Fatalf("the page with review off: %d %q, want the file as stored", plain.status, plain.body)
	}
	for _, path := range layer {
		wantStatus(t, newBrowser(t, addr).call(http.MethodGet, host+path, ""), http.StatusNotFound, path+" with review off")
	}

	// On: the same address serves the page with the layer's script, as
	// another page to a cache.
	on, err := user.Patch(ctx, "plans", api.UpdateArtifactRequest{Review: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	if !on.Artifact.Review || on.Artifact.LatestVersion != 1 {
		t.Errorf("Patch with review on = review %t, latest version %d; want on and no new version", on.Artifact.Review, on.Artifact.LatestVersion)
	}
	served := get(t, client(addr), host+"/")
	if served.status != http.StatusOK || served.body != underReview(page) {
		t.Fatalf("the page with review on: %d %q, want %q", served.status, served.body, underReview(page))
	}
	if off, on := plain.header.Get("ETag"), served.header.Get("ETag"); off == "" || on == "" || off == on {
		t.Errorf("ETag with review off %q and on %q, want two validators that differ", off, on)
	}
	if got := served.header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("the page with review on has Cache-Control %q, want no-cache", got)
	}
	if csp := served.header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "connect-src 'self'") {
		t.Errorf("the page's policy = %q, want it to let the layer load and call home", csp)
	}
	conditional := func(etag string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, host+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("If-None-Match", etag)
		resp, err := client(addr).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := conditional(plain.header.Get("ETag")); got != http.StatusOK {
		t.Errorf("a browser that kept the page without the layer is answered %d, want 200 and the page with it", got)
	}
	if got := conditional(served.header.Get("ETag")); got != http.StatusNotModified {
		t.Errorf("a browser that kept the page with the layer is answered %d, want 304", got)
	}
	for path, contentType := range map[string]string{"/.kazari/review.js": "text/javascript", "/.kazari/review.css": "text/css"} {
		if f := get(t, client(addr), host+path); f.status != http.StatusOK || !strings.HasPrefix(f.header.Get("Content-Type"), contentType) {
			t.Errorf("%s: %d, Content-Type %q; want 200 and %s", path, f.status, f.header.Get("Content-Type"), contentType)
		}
	}
	// A version's own address carries the layer too, and is no longer a
	// page that never changes.
	pinned := get(t, client(addr), "http://plans--v1.localhost/")
	if pinned.status != http.StatusOK || pinned.body != underReview(page) || pinned.header.Get("Cache-Control") != "no-cache" ||
		!strings.Contains(pinned.header.Get("Link"), `<http://plans.localhost/>; rel="canonical"`) {
		t.Errorf("version 1's own host: %d %q, Cache-Control %q, Link %q; want the page with the layer, no-cache and the canonical address",
			pinned.status, pinned.body, pinned.header.Get("Cache-Control"), pinned.header.Get("Link"))
	}

	// The page has no other address for its comments.
	wantStatus(t, get(t, client(addr), "http://plans--review.localhost/"), http.StatusNotFound, "the host plans--review")

	// A visitor nobody knows is a guest, told where a member signs in.
	ana := newBrowser(t, addr)
	who := decode[layerMe](t, ana.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me without a cookie")
	if who.Viewer.Kind != "guest" || who.Viewer.Name != "" || who.Viewer.Link != "" || who.Viewer.Moderator || who.SignIn != "/.kazari/review/signin" ||
		who.Slug != "plans" || who.Version != 1 || who.Staged || who.Published != host+"/" || who.VersionURL != "http://plans--v{n}.localhost/" || who.Theme != "dark" {
		t.Errorf("me without a cookie = %+v; want a guest without a name, the sign-in address and the page's addresses", who)
	}
	const thread = `{"file":"index.html","anchor":{"kind":"text","quote":{"exact":"billed yearly","prefix":"Team plan, ","suffix":"."}},"body":"Per seat?"}`
	wantStatus(t, ana.call(http.MethodPost, host+"/.kazari/review/threads", thread), http.StatusForbidden, "a thread before a name")
	if named := decode[layerMe](t, ana.call(http.MethodPost, host+"/.kazari/review/guest", `{"name":"Ana"}`), http.StatusOK, "naming a guest"); named.Viewer.Name != "Ana" || named.SignIn == "" {
		t.Errorf("after naming, me = %+v; want Ana, still offered the sign-in", named)
	}
	opened := decode[layerThread](t, ana.call(http.MethodPost, host+"/.kazari/review/threads", thread), http.StatusCreated, "a guest's thread")
	if c := opened.Comments[0]; opened.Number != 1 || opened.Placement.State != "bound" || !opened.MayResolve ||
		c.Author.Kind != "guest" || c.Author.Name != "Ana" || c.Author.Link != "" || !c.Author.Mine || !c.MayEdit {
		t.Errorf("a guest's thread = %+v; want #1, bound, Ana's own, with no link named", opened)
	}
	replied := decode[layerThread](t, ana.call(http.MethodPost, host+"/.kazari/review/threads/1/comments", `{"body":"Or per team?"}`), http.StatusCreated, "a guest's reply")
	if len(replied.Comments) != 2 || replied.Comments[1].Author.Name != "Ana" {
		t.Errorf("a guest's reply = %+v, want a second comment by Ana", replied.Comments)
	}

	// Another browser is another guest: it has no name, and Ana's
	// comments are not its own.
	ben := newBrowser(t, addr)
	if me := decode[layerMe](t, ben.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me in a second browser"); me.Viewer.Name != "" {
		t.Errorf("a second browser is named %q, want no name", me.Viewer.Name)
	}
	decode[layerMe](t, ben.call(http.MethodPost, host+"/.kazari/review/guest", `{"name":"Ben"}`), http.StatusOK, "naming the second guest")
	seen := decode[layerThreads](t, ben.call(http.MethodGet, host+"/.kazari/review/threads", ""), http.StatusOK, "threads in the second browser")
	if len(seen.Threads) != 1 || seen.Threads[0].MayResolve || seen.Threads[0].Comments[0].Author.Mine || seen.Threads[0].Comments[0].MayEdit {
		t.Errorf("the second guest sees %+v; want Ana's thread, not theirs to resolve or edit", seen.Threads)
	}
	wantStatus(t, ben.call(http.MethodPatch, host+"/.kazari/review/comments/"+itoa(opened.Comments[0].ID), `{"body":"Mine now."}`), http.StatusForbidden,
		"a guest editing another guest's comment")
	both := decode[layerThread](t, ben.call(http.MethodPost, host+"/.kazari/review/threads/1/comments", `{"body":"Per seat, I think."}`), http.StatusCreated, "the second guest's reply")
	if c := both.Comments[2]; c.Author.Name != "Ben" || !c.Author.Mine || both.Comments[1].Author.Mine {
		t.Errorf("the second guest's reply = %+v; want Ben's own, after Ana's that is not", both.Comments)
	}
	if again := decode[layerMe](t, ana.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me in the first browser again"); again.Viewer.Name != "Ana" {
		t.Errorf("the first browser is now named %q, want Ana", again.Viewer.Name)
	}

	// A key is a tool's: it reads the page, and the comments over the API.
	for _, path := range []string{"/.kazari/review/me", "/.kazari/review/threads"} {
		refused := do(t, client(addr), http.MethodGet, host+path, reader.Key, "")
		if msg := errorMessage(t, refused, http.StatusUnauthorized, path+" with a key"); !strings.Contains(msg, "a key reads and answers them through the API") {
			t.Errorf("%s with a key is refused with %q, want it to name the API", path, msg)
		}
	}
	wantStatus(t, do(t, client(addr), http.MethodPost, host+"/.kazari/review/threads", reader.Key, ""), http.StatusUnauthorized, "a thread with a key")
	if ok := do(t, client(addr), http.MethodGet, host+"/", reader.Key, ""); ok.status != http.StatusOK {
		t.Errorf("the page with the same key: status %d, want 200", ok.status)
	}
	list, err := user.ListComments(ctx, "plans", apiclient.CommentParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].CommentCount != 3 || list.Items[0].Comments[0].Author != (api.CommentAuthor{Kind: "guest", Name: "Ana"}) {
		t.Errorf("the thread over the API = %+v; want one of three comments, opened by the guest Ana of no link", list.Items)
	}

	// A member signs in from the page, comes back to where they were, and
	// is then themselves there.
	signIn := ana.follow(ana.get(host+"/.kazari/review/signin?path=/x"), "the layer's sign-in")
	if u, err := url.Parse(signIn); err != nil || u.Host != "mcp.localhost" || u.Path != "/oauth/signin" || u.Query().Get("host") != "plans" || u.Query().Get("path") != "/x" {
		t.Fatalf("the layer's sign-in goes to %q, want the sign-in host, for plans and back to /x", signIn)
	}
	if back := ana.signInWithKey(signIn, key); back != "/x" {
		t.Errorf("the sign-in returned to %q, want /x", back)
	}
	member := decode[layerMe](t, ana.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me once signed in")
	if member.Viewer.Kind != "member" || member.Viewer.Handle != "peter" || !member.Viewer.Moderator || member.SignIn != "" {
		t.Errorf("me once signed in = %+v; want the member peter, who owns the page, and no sign-in address", member)
	}
	wantStatus(t, ana.call(http.MethodPost, host+"/.kazari/review/guest", `{"name":"Ana"}`), http.StatusUnprocessableEntity, "a member typing a guest's name")
	wantStatus(t, ana.call(http.MethodPost, host+"/.kazari/review/signin", `{}`), http.StatusMethodNotAllowed, "a POST to the layer's sign-in")

	// Off again: the page is the file it was, the layer is gone for the
	// member too, and the threads are kept.
	off, err := user.Update(ctx, "plans", api.UpdateArtifactRequest{Review: new(false)})
	if err != nil {
		t.Fatal(err)
	}
	if off.Artifact.Review || off.Artifact.LatestVersion != 1 {
		t.Errorf("Update with review off = review %t, latest version %d; want off and no new version", off.Artifact.Review, off.Artifact.LatestVersion)
	}
	if again := get(t, client(addr), host+"/"); again.body != page || again.header.Get("ETag") != plain.header.Get("ETag") {
		t.Errorf("the page with review off again: %q, ETag %q; want the file and its first validator %q", again.body, again.header.Get("ETag"), plain.header.Get("ETag"))
	}
	for _, path := range layer {
		wantStatus(t, ana.call(http.MethodGet, host+path, ""), http.StatusNotFound, path+" with review off again")
	}
	if list, err := user.ListComments(ctx, "plans", apiclient.CommentParams{}); err != nil || len(list.Items) != 1 {
		t.Errorf("the threads with review off = %+v, %v; want the one thread still", list, err)
	}
	if _, err := user.Patch(ctx, "plans", api.UpdateArtifactRequest{Review: new(true)}); err != nil {
		t.Fatal(err)
	}
	if me := decode[layerMe](t, ben.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me once review is on again"); me.Viewer.Name != "Ben" {
		t.Errorf("with review on again the second guest is named %q, want Ben still", me.Viewer.Name)
	}
}

// A members page under review: the layer is for those who may open the
// page and write on it, a member and the guest of a share link made for
// comments. A link that only opens the page reads no comment, a key
// neither, and nobody is sent to sign in from the layer. The address of a
// staged version carries the layer for those it opens for.
func TestReviewOnMembersPageEndToEnd(t *testing.T) {
	addr, admin, user, key := withMember(t, testConfig(t))
	ctx := t.Context()
	reader, err := admin.IssueKey(ctx, "peter", api.IssueKeyRequest{Label: "screenshots", Scopes: []string{auth.ScopeRead}})
	if err != nil {
		t.Fatal(err)
	}
	const (
		page   = "<!doctype html><html><body><h1>Team</h1><p>Team plan, billed yearly.</p></body></html>"
		staged = "<!doctype html><html><body><h1>Team</h1><p>Team plan, billed monthly.</p></body></html>"
		host   = "http://team.localhost"
		next   = "http://team--v2.localhost"
		me     = "/.kazari/review/me"
	)
	created, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "team", Visibility: "members", Review: true,
		Files: []api.FileInput{{Path: "index.html", Content: page}}})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Artifact.Review {
		t.Errorf("an artifact created with review has it off")
	}
	if _, err := user.Update(ctx, "team", api.UpdateArtifactRequest{Stage: true, Files: []api.FileInput{{Path: "index.html", Content: staged}}}); err != nil {
		t.Fatal(err)
	}

	// Without access there is no page, no comment and no way in but the
	// page's own sign-in.
	wantStatus(t, get(t, client(addr), host+"/"), http.StatusUnauthorized, "the page without access")
	stranger := newBrowser(t, addr)
	refused := stranger.call(http.MethodGet, host+me, "")
	if msg := errorMessage(t, refused, http.StatusUnauthorized, "me without access"); !strings.Contains(msg, "sign in to comment on this page") {
		t.Errorf("me without access is refused with %q, want it to say to sign in", msg)
	}
	for name, want := range map[string]string{"Cross-Origin-Resource-Policy": "same-origin", "Cross-Origin-Opener-Policy": "same-origin"} {
		if got := refused.header.Get(name); got != want {
			t.Errorf("the refusal of me has %s %q, want %q", name, got, want)
		}
	}
	wantStatus(t, stranger.call(http.MethodGet, host+"/.kazari/review/threads", ""), http.StatusUnauthorized, "threads without access")
	wantStatus(t, stranger.get(host+"/.kazari/review/signin?path=/x"), http.StatusNotFound, "the layer's sign-in on a members page")

	// A read-only key opens the page, as it does any members page, and
	// none of the layer.
	if ok := do(t, client(addr), http.MethodGet, host+"/", reader.Key, ""); ok.status != http.StatusOK {
		t.Errorf("the page with a read-only key: status %d, want 200", ok.status)
	}
	withKey := do(t, client(addr), http.MethodGet, host+me, reader.Key, "")
	if msg := errorMessage(t, withKey, http.StatusUnauthorized, "me with a key"); !strings.Contains(msg, "a key reads and answers them through the API") {
		t.Errorf("me with a key is refused with %q, want it to name the API", msg)
	}
	wantStatus(t, do(t, client(addr), http.MethodPost, host+"/.kazari/review/threads", reader.Key, ""), http.StatusUnauthorized, "a thread with a key")

	// A member signs in to the page, and comments as themselves.
	member := newBrowser(t, addr)
	if back := member.signInWithKey(member.follow(member.get(host+"/?from=mail"), "navigation to the page"), key); back != "/?from=mail" {
		t.Fatalf("the callback returned to %q", back)
	}
	served := member.get(host + "/")
	if served.status != http.StatusOK || served.body != underReview(page) {
		t.Fatalf("the page for a member: %d %q, want %q", served.status, served.body, underReview(page))
	}
	for name, want := range map[string]string{
		"Cache-Control": "private, no-cache", "X-Robots-Tag": "noindex", "Cross-Origin-Resource-Policy": "same-origin", "Cross-Origin-Opener-Policy": "same-origin",
	} {
		if got := served.header.Get(name); got != want {
			t.Errorf("the page for a member has %s %q, want %q", name, got, want)
		}
	}
	who := decode[layerMe](t, member.call(http.MethodGet, host+me, ""), http.StatusOK, "me as a member")
	if who.Viewer.Kind != "member" || who.Viewer.Handle != "peter" || !who.Viewer.Moderator || who.SignIn != "" ||
		who.Version != 1 || who.Staged || who.LatestVersion != 2 || who.Published != host+"/" || who.VersionURL != "http://team--v{n}.localhost/" {
		t.Errorf("me as the owner = %+v", who)
	}
	opened := decode[layerThread](t, member.call(http.MethodPost, host+"/.kazari/review/threads",
		`{"file":"index.html","anchor":{"kind":"text","quote":{"exact":"Team plan","prefix":"","suffix":", billed"}},"body":"Which teams?"}`),
		http.StatusCreated, "a member's thread")
	if c := opened.Comments[0]; opened.Number != 1 || c.Author.Kind != "member" || c.Author.Handle != "peter" || !c.Author.Mine {
		t.Errorf("a member's thread = %+v; want #1, peter's own", opened)
	}

	// The staged version's own address, by the session on the MCP host.
	member.follow(member.get(member.follow(member.get(member.follow(member.get(next+"/"), "the staged version's host")), "silent sign-in")), "callback")
	if got := member.get(next + "/"); got.status != http.StatusOK || got.body != underReview(staged) {
		t.Errorf("the staged version for a member: %d %q, want %q", got.status, got.body, underReview(staged))
	}
	if js := member.get(next + "/.kazari/review.js"); js.status != http.StatusOK {
		t.Errorf("the layer's script on the staged version's host: status %d, want 200", js.status)
	}
	if at := decode[layerMe](t, member.call(http.MethodGet, next+me, ""), http.StatusOK, "me on the staged version"); at.Version != 2 || !at.Staged || at.Viewer.Handle != "peter" {
		t.Errorf("me on the staged version = %+v; want version 2, staged, for peter", at)
	}
	if there := decode[layerThreads](t, member.call(http.MethodGet, next+"/.kazari/review/threads", ""), http.StatusOK, "threads on the staged version"); len(there.Threads) != 1 || there.Threads[0].Number != 1 {
		t.Errorf("the staged version shows %+v, want the artifact's one thread", there.Threads)
	}

	// A share link that opens the page shows it, and no comment.
	reading, err := user.CreateShareLink(ctx, "team", api.ShareLinkRequest{Label: "reader"})
	if err != nil {
		t.Fatal(err)
	}
	outsider := newBrowser(t, addr)
	if back := outsider.follow(outsider.get(reading.URL), "a share link"); back != "/" {
		t.Fatalf("the share link returned to %q", back)
	}
	if got := outsider.get(host + "/"); got.status != http.StatusOK || !strings.Contains(got.body, "Team plan, billed yearly.") {
		t.Fatalf("the page through a share link: %d %q", got.status, got.body)
	}
	if msg := errorMessage(t, outsider.call(http.MethodGet, host+me, ""), http.StatusUnauthorized, "me through a link without the right to comment"); !strings.Contains(msg, "a link made for comments") {
		t.Errorf("me through a link without the right is refused with %q, want it to name a link made for comments", msg)
	}
	wantStatus(t, outsider.call(http.MethodGet, host+"/.kazari/review/threads", ""), http.StatusUnauthorized, "threads through a link without the right to comment")
	wantStatus(t, outsider.call(http.MethodPost, host+"/.kazari/review/guest", `{"name":"Eve"}`), http.StatusUnauthorized, "a name through a link without the right to comment")

	// One made for comments opens the same address, for a guest who
	// writes under the link's label.
	commenting, err := user.CreateShareLink(ctx, "team", api.ShareLinkRequest{Label: "Acme", Comment: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(commenting.URL, host+"/.kazari/share?token=") {
		t.Fatalf("a comment link's URL = %q, want the share address of the page's own host", commenting.URL)
	}
	guest := newBrowser(t, addr)
	if back := guest.follow(guest.get(commenting.URL), "comment link"); back != "/" {
		t.Fatalf("the comment link returned to %q", back)
	}
	if got := guest.get(host + "/"); got.status != http.StatusOK || got.body != underReview(page) {
		t.Fatalf("the page for the guest of a comment link: %d %q", got.status, got.body)
	}
	if as := decode[layerMe](t, guest.call(http.MethodGet, host+me, ""), http.StatusOK, "me as a link's guest"); as.Viewer.Kind != "guest" || as.Viewer.Name != "" ||
		as.Viewer.Link != "Acme" || as.Viewer.Moderator || as.SignIn != "" {
		t.Errorf("me as a link's guest = %+v; want a guest of Acme without a name, and no sign-in address on a members page", as)
	}
	decode[layerMe](t, guest.call(http.MethodPost, host+"/.kazari/review/guest", `{"name":"Ana"}`), http.StatusOK, "naming the link's guest")
	replied := decode[layerThread](t, guest.call(http.MethodPost, host+"/.kazari/review/threads/1/comments", `{"body":"Ours, please."}`), http.StatusCreated, "the guest's reply")
	if c := replied.Comments[1]; c.Author.Kind != "guest" || c.Author.Name != "Ana" || c.Author.Link != "Acme" || !c.Author.Mine {
		t.Errorf("the guest's reply = %+v; want Ana's own, under the label Acme", c)
	}
	// The link names no version, so the staged one stays shut.
	wantStatus(t, guest.get(strings.Replace(commenting.URL, host, next, 1)), http.StatusForbidden, "a comment link on a staged version it does not name")
	wantStatus(t, guest.call(http.MethodGet, next+me, ""), http.StatusUnauthorized, "me on a staged version the link does not name")

	// A link that names the staged version opens its address, with the
	// layer.
	preview, err := user.CreateShareLink(ctx, "team", api.ShareLinkRequest{Label: "Acme preview", Comment: true, Version: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(preview.URL, next+"/.kazari/share?token=") {
		t.Fatalf("a comment link for version 2: URL %q, want the share address of the version's host", preview.URL)
	}
	early := newBrowser(t, addr)
	early.follow(early.get(preview.URL), "preview link")
	if got := early.get(next + "/"); got.status != http.StatusOK || got.body != underReview(staged) {
		t.Fatalf("the staged version for the guest of a preview link: %d %q", got.status, got.body)
	}
	if as := decode[layerMe](t, early.call(http.MethodGet, next+me, ""), http.StatusOK, "me through a preview link"); as.Viewer.Link != "Acme preview" || as.Version != 2 || !as.Staged {
		t.Errorf("me through a preview link = %+v; want a guest of Acme preview on staged version 2", as)
	}
	decode[layerMe](t, early.call(http.MethodPost, next+"/.kazari/review/guest", `{"name":"Bo"}`), http.StatusOK, "naming the preview link's guest")
	onStaged := decode[layerThread](t, early.call(http.MethodPost, next+"/.kazari/review/threads", `{"file":"index.html","anchor":{"kind":"page"},"body":"Monthly suits us."}`),
		http.StatusCreated, "a thread on the staged version")
	if onStaged.Number != 2 || onStaged.Version != 2 || onStaged.Comments[0].Author.Link != "Acme preview" {
		t.Errorf("a thread on the staged version = %+v; want #2, written on version 2 under Acme preview", onStaged)
	}

	// Revoking the link ends the guest's reading and writing.
	if err := user.RevokeShareLink(ctx, "team", commenting.ShareLink.Prefix); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, guest.call(http.MethodGet, host+me, ""), http.StatusUnauthorized, "me after the link was revoked")
	wantStatus(t, guest.get(host+"/"), http.StatusFound, "the page after the link was revoked")
}

// Where the instance keeps no comments, review cannot be turned on, no
// page carries the layer, one that had it on included, and no link carries
// the right to comment.
func TestReviewOff(t *testing.T) {
	cfg := testConfig(t)
	const page = "<html><body>plans</body></html>"
	before := start(t, cfg)
	addr := before.app.Addrs().HTTP
	ctx := t.Context()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	if _, err := admin.CreateUser(ctx, api.CreateUserRequest{Handle: "peter"}); err != nil {
		t.Fatal(err)
	}
	issued, err := admin.IssueKey(ctx, "peter", api.IssueKeyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: client(addr)}).Create(ctx, api.CreateArtifactRequest{
		Slug: "plans", Review: true, Files: []api.FileInput{{Path: "index.html", Content: page}}}); err != nil {
		t.Fatal(err)
	}
	if got := get(t, client(addr), "http://plans.localhost/"); got.body != underReview(page) {
		t.Fatalf("the page while the instance keeps comments: %q, want %q", got.body, underReview(page))
	}
	before.stop()
	select {
	case err := <-before.done:
		before.done <- err
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	cfg.Review.Enabled = false
	addr = start(t, cfg).app.Addrs().HTTP
	user := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: client(addr)})
	if got := get(t, client(addr), "http://plans.localhost/"); got.status != http.StatusOK || got.body != page {
		t.Errorf("a page with review on, where the instance keeps no comments: %d %q; want the file as stored", got.status, got.body)
	}
	for _, path := range []string{"/.kazari/review.js", "/.kazari/review/me", "/.kazari/review/signin?path=/"} {
		wantStatus(t, newBrowser(t, addr).call(http.MethodGet, "http://plans.localhost"+path, ""), http.StatusNotFound, path+" where the instance keeps no comments")
	}
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "more", Review: true, Files: []api.FileInput{{Path: "index.html", Content: page}}}); !apiclient.IsCode(err, api.CodeInvalidArgument) {
		t.Errorf("creating an artifact with review on: %v, want invalid_argument", err)
	}
	if _, err := user.Patch(ctx, "plans", api.UpdateArtifactRequest{Review: new(true)}); !apiclient.IsCode(err, api.CodeInvalidArgument) {
		t.Errorf("turning review on: %v, want invalid_argument", err)
	}
	if res, err := user.Patch(ctx, "plans", api.UpdateArtifactRequest{Review: new(false)}); err != nil || res.Artifact.Review {
		t.Errorf("turning review off = %+v, %v; want it off", res, err)
	}
	if _, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Comment: true}); !apiclient.IsCode(err, api.CodeInvalidArgument) {
		t.Errorf("a comment link where the instance keeps no comments: %v, want invalid_argument", err)
	}
	if _, err := user.ListComments(ctx, "plans", apiclient.CommentParams{}); !apiclient.IsCode(err, api.CodeReviewDisabled) {
		t.Errorf("listing comments where the instance keeps none: %v, want review_disabled", err)
	}
}

// call sends a request of the comment layer: JSON, from the page of the
// host it is for.
func (b *browser) call(method, rawURL, body string) response {
	b.t.Helper()
	req, err := http.NewRequest(method, rawURL, strings.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", "http://"+req.URL.Host)
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := b.hc.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return response{status: resp.StatusCode, header: resp.Header, body: string(raw)}
}

// decode reads a JSON answer with the status it must have.
func decode[T any](t *testing.T, r response, status int, what string) T {
	t.Helper()
	wantStatus(t, r, status, what)
	var out T
	if err := json.Unmarshal([]byte(r.body), &out); err != nil {
		t.Fatalf("%s: %v in %q", what, err, truncate(r.body))
	}
	return out
}

// What the tests read of the layer's answers.
type (
	layerMe struct {
		Slug          string `json:"slug"`
		Version       int    `json:"version"`
		Staged        bool   `json:"staged"`
		LatestVersion int    `json:"latest_version"`
		Published     string `json:"published"`
		VersionURL    string `json:"version_url"`
		SignIn        string `json:"sign_in"`
		Theme         string `json:"theme"`
		Viewer        struct {
			Kind, Name, Handle, Link string
			Moderator                bool
		} `json:"viewer"`
	}
	layerThread struct {
		Number    int    `json:"number"`
		Status    string `json:"status"`
		Version   int    `json:"version"`
		Path      string `json:"path"`
		Placement struct {
			Version int    `json:"version"`
			State   string `json:"state"`
		} `json:"placement"`
		ResolvedIn int  `json:"resolved_in"`
		MayResolve bool `json:"may_resolve"`
		Comments   []struct {
			ID      int64  `json:"id"`
			Kind    string `json:"kind"`
			Body    string `json:"body"`
			Edited  bool   `json:"edited"`
			Deleted bool   `json:"deleted"`
			Author  struct {
				Kind, Name, Handle, Link string
				Mine                     bool
			} `json:"author"`
			MayEdit   bool `json:"may_edit"`
			MayDelete bool `json:"may_delete"`
		} `json:"comments"`
	}
	layerThreads struct {
		Threads []layerThread `json:"threads"`
		Next    string        `json:"next"`
	}
)

// The comment layer's own requests on a members page, by a member and by
// the guest of a share link who types a name: what each may write, what
// each is told they may do, and how the same comments read over the API.
func TestReviewLayerEndToEnd(t *testing.T) {
	addr, admin, user, key := withMember(t, testConfig(t))
	ctx := t.Context()
	const page = "<!doctype html><html><body><h1>Plans</h1><p>Team plan, billed yearly.</p></body></html>"
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "plans", Visibility: "members", Review: true,
		Files: []api.FileInput{{Path: "index.html", Content: page}}}); err != nil {
		t.Fatal(err)
	}
	const host = "http://plans.localhost"

	member := newBrowser(t, addr)
	member.signInWithKey(member.follow(member.get(host+"/"), "navigation"), key)
	if served := member.get(host + "/"); served.body != underReview(page) {
		t.Fatalf("the page under review is served as %q, want %q", served.body, underReview(page))
	}

	me := decode[layerMe](t, member.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me as a member")
	if me.Slug != "plans" || me.Version != 1 || me.LatestVersion != 1 || me.Viewer.Kind != "member" || me.Viewer.Handle != "peter" || !me.Viewer.Moderator ||
		me.Published != host+"/" || me.VersionURL != "http://plans--v{n}.localhost/" {
		t.Errorf("me as the owner = %+v", me)
	}

	opened := decode[layerThread](t, member.call(http.MethodPost, host+"/.kazari/review/threads",
		`{"file":"index.html","anchor":{"kind":"text","quote":{"exact":"billed  yearly","prefix":"Team plan, ","suffix":"."},"element":{"tag":"P","text":"Team plan, billed yearly."},"viewport":{"width":1440,"height":900,"dpr":2}},"body":"Per seat?"}`),
		http.StatusCreated, "a member's thread")
	if opened.Number != 1 || opened.Status != "open" || opened.Version != 1 || opened.Path != "index.html" || opened.Placement.State != "bound" ||
		!opened.MayResolve || len(opened.Comments) != 1 {
		t.Fatalf("a member's thread = %+v", opened)
	}
	if c := opened.Comments[0]; c.Author.Kind != "member" || c.Author.Handle != "peter" || !c.Author.Mine || !c.MayEdit || !c.MayDelete || c.Body != "Per seat?" {
		t.Errorf("the member's own comment = %+v", c)
	}

	// A guest opens the comment link, reads, and writes once named.
	link, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Label: "Acme", Comment: true})
	if err != nil {
		t.Fatal(err)
	}
	guest := newBrowser(t, addr)
	guest.follow(guest.get(link.URL), "comment link")
	who := decode[layerMe](t, guest.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me as a guest")
	if who.Viewer.Kind != "guest" || who.Viewer.Name != "" || who.Viewer.Link != "Acme" || who.Viewer.Moderator {
		t.Errorf("me as a guest without a name = %+v", who.Viewer)
	}
	seen := decode[layerThreads](t, guest.call(http.MethodGet, host+"/.kazari/review/threads", ""), http.StatusOK, "threads as a guest")
	if len(seen.Threads) != 1 || seen.Threads[0].MayResolve || seen.Threads[0].Comments[0].Author.Mine || seen.Threads[0].Comments[0].MayDelete {
		t.Errorf("a guest sees %+v; want the member's thread, not theirs to resolve or change", seen.Threads)
	}
	wantStatus(t, guest.call(http.MethodPost, host+"/.kazari/review/threads/1/comments", `{"body":"Per team, please."}`), http.StatusForbidden,
		"a guest's reply before a name")
	wantStatus(t, guest.call(http.MethodPost, host+"/.kazari/review/guest", `{"name":"  "}`), http.StatusUnprocessableEntity, "an empty name")
	named := decode[layerMe](t, guest.call(http.MethodPost, host+"/.kazari/review/guest", `{"name":" Ana  María "}`), http.StatusOK, "naming the guest")
	if named.Viewer.Name != "Ana María" {
		t.Errorf("after naming, me = %+v", named.Viewer)
	}
	if again := decode[layerMe](t, guest.call(http.MethodPost, host+"/.kazari/review/guest", `{"name":"Someone else"}`), http.StatusOK, "naming twice"); again.Viewer.Name != "Ana María" {
		t.Errorf("a second name replaced the first: %+v", again.Viewer)
	}
	replied := decode[layerThread](t, guest.call(http.MethodPost, host+"/.kazari/review/threads/1/comments", `{"body":"Per team, please."}`),
		http.StatusCreated, "a guest's reply")
	if c := replied.Comments[1]; c.Author.Kind != "guest" || c.Author.Name != "Ana María" || c.Author.Link != "Acme" || !c.Author.Mine || !c.MayEdit {
		t.Errorf("the guest's reply = %+v", c)
	}
	wantStatus(t, guest.call(http.MethodPost, host+"/.kazari/review/threads/1/resolve", `{}`), http.StatusForbidden, "a guest resolving a member's thread")
	own := decode[layerThread](t, guest.call(http.MethodPost, host+"/.kazari/review/threads", `{"file":"index.html","anchor":{"kind":"page"},"body":"Looks good."}`),
		http.StatusCreated, "a guest's thread")
	if own.Number != 2 || !own.MayResolve {
		t.Errorf("a guest's own thread = %+v, want #2 and theirs to resolve", own)
	}
	edited := decode[layerThread](t, guest.call(http.MethodPatch, host+"/.kazari/review/comments/"+itoa(own.Comments[0].ID), `{"body":"Looks good to me."}`),
		http.StatusOK, "a guest editing their comment")
	if c := edited.Comments[0]; c.Body != "Looks good to me." || !c.Edited {
		t.Errorf("after the edit = %+v", c)
	}
	wantStatus(t, guest.call(http.MethodDelete, host+"/.kazari/review/comments/"+itoa(opened.Comments[0].ID), ""), http.StatusForbidden,
		"a guest deleting a member's comment")
	resolved := decode[layerThread](t, guest.call(http.MethodPost, host+"/.kazari/review/threads/2/resolve", `{}`), http.StatusOK, "a guest resolving their thread")
	if resolved.Status != "resolved" || resolved.ResolvedIn != 1 {
		t.Errorf("after the guest's resolve = %+v", resolved)
	}

	// Another browser with the same link has no name, and the name of one
	// link writes through no other.
	if other := newBrowser(t, addr); true {
		other.follow(other.get(link.URL), "the comment link in another browser")
		if me := decode[layerMe](t, other.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me in another browser"); me.Viewer.Name != "" {
			t.Errorf("another browser with the link is named %q, want no name", me.Viewer.Name)
		}
	}
	second, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Label: "Another client", Comment: true})
	if err != nil {
		t.Fatal(err)
	}
	guest.follow(guest.get(second.URL), "a second comment link in the guest's browser")
	if me := decode[layerMe](t, guest.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me through the second link"); me.Viewer.Name != "" || me.Viewer.Link != "Another client" {
		t.Errorf("through another link the guest is %+v, want no name yet", me.Viewer)
	}

	// The owner moderates: reopens the guest's thread and deletes a comment.
	all := decode[layerThreads](t, member.call(http.MethodGet, host+"/.kazari/review/threads", ""), http.StatusOK, "threads as the owner")
	if len(all.Threads) != 2 || !all.Threads[0].Comments[1].MayDelete || all.Threads[0].Comments[1].MayEdit || all.Threads[1].Status != "resolved" {
		t.Errorf("the owner sees %+v; want both threads, the guest's comment theirs to delete and not to edit", all.Threads)
	}
	reopened := decode[layerThread](t, member.call(http.MethodPost, host+"/.kazari/review/threads/2/reopen", `{}`), http.StatusOK, "the owner reopening")
	if reopened.Status != "open" {
		t.Errorf("after the reopen = %+v", reopened)
	}
	removed := decode[layerThread](t, member.call(http.MethodDelete, host+"/.kazari/review/comments/"+itoa(replied.Comments[1].ID), ""), http.StatusOK, "the owner deleting a guest's comment")
	if c := removed.Comments[1]; !c.Deleted || c.Body != "" {
		t.Errorf("after the delete = %+v", c)
	}

	// Over the API the comments carry who wrote them and through which link.
	list, err := user.ListComments(ctx, "plans", apiclient.CommentParams{Status: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 || list.Items[1].Comments[0].Author != (api.CommentAuthor{Kind: "guest", Name: "Ana María", Link: "Acme", LinkPrefix: link.ShareLink.Prefix}) {
		t.Errorf("the guest's thread over the API = %+v", list.Items)
	}
	if got := list.Items[0].Anchor.Quote; got == nil || got.Exact != "billed yearly" || got.Prefix != "Team plan," {
		t.Errorf("the member's anchor over the API = %+v, want the quote with its white space collapsed", got)
	}

	// The audit trail names the guest's link and holds no comment.
	events, err := admin.Audit(ctx, apiclient.AuditParams{Slug: "plans"})
	if err != nil {
		t.Fatal(err)
	}
	guests := 0
	for _, e := range events.Events {
		if strings.Contains(strings.Join(slices.Collect(maps.Values(e.Details)), " "), "Per team") {
			t.Errorf("the audit event %s holds a comment's text: %v", e.Action, e.Details)
		}
		if e.Action == audit.CommentCreate && e.Details["link"] == link.ShareLink.Prefix {
			guests++
		}
	}
	if guests != 2 {
		t.Errorf("%d comment.create events name the guest's link, want 2", guests)
	}

	// Revoking the link ends the guest's writing; what they wrote stays.
	if err := user.RevokeShareLink(ctx, "plans", second.ShareLink.Prefix); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, guest.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusUnauthorized, "the guest after the link was revoked")
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// The running server looks for the open threads in every version added,
// says so in the result of the write, and gives a reader of that version
// the words as it holds them.
func TestNewVersionPlacesThreads(t *testing.T) {
	addr, _, user, _ := withMember(t, testConfig(t))
	ctx := t.Context()
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "plans", Review: true, Files: []api.FileInput{
		{Path: "index.html", Content: "<h1>Plans</h1><p>Team plan, billed yearly per seat.</p>"},
		{Path: "notes.md", Content: "# Notes\n\nThe export runs *every night* at two.\n"},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []api.CommentRequest{
		{Path: "index.html", Quote: "billed yearly per seat", Body: "Per seat?"},
		{Path: "notes.md", Quote: "runs every night at two", Body: "In which time zone?"},
	} {
		if _, err := user.AddComment(ctx, "plans", c); err != nil {
			t.Fatalf("AddComment on %s: %v", c.Path, err)
		}
	}

	res, err := user.Update(ctx, "plans", api.UpdateArtifactRequest{Files: []api.FileInput{
		{Path: "index.html", Content: "<h1>Plans</h1><p>Team plan, billed yearly per active seat.</p>"},
		{Path: "notes.md", Content: "# Notes\n\nThe export is switched off for now.\n"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if c := res.Comments; c == nil || c.Open != 2 || len(c.Moved) != 1 || c.Moved[0] != 1 || len(c.Gone) != 1 || c.Gone[0] != 2 {
		t.Fatalf("the update's comments = %+v; want 2 open, #1 moved and #2, on the Markdown page, gone", c)
	}

	shown := decode[struct {
		Threads []struct {
			Number    int `json:"number"`
			Placement struct {
				Version int    `json:"version"`
				State   string `json:"state"`
				Anchor  struct {
					Quote struct {
						Exact string `json:"exact"`
					} `json:"quote"`
				} `json:"anchor"`
			} `json:"placement"`
		} `json:"threads"`
	}](t, newBrowser(t, addr).call(http.MethodGet, "http://plans.localhost/.kazari/review/threads", ""), http.StatusOK, "threads on the new version")
	if len(shown.Threads) != 2 {
		t.Fatalf("the layer is given %d threads, want 2", len(shown.Threads))
	}
	if p := shown.Threads[0].Placement; p.Version != 2 || p.State != "moved" || p.Anchor.Quote.Exact != "billed yearly per active seat" {
		t.Errorf("the layer is given thread 1 placed %+v, want moved in version 2 with the new words", p)
	}
	if p := shown.Threads[1].Placement; p.Version != 2 || p.State != "gone" {
		t.Errorf("the layer is given thread 2 placed %+v, want gone in version 2", p)
	}
}

// A browser already signed in that is sent to the layer's sign-in of a
// page anyone may open is asked on the sign-in host, and stays a guest
// until the person continues there; a members page opens without asking.
func TestReviewSignInAsksWhenSignedIn(t *testing.T) {
	addr, _, user, key := withMember(t, testConfig(t))
	ctx := t.Context()
	const page = "<!doctype html><html><body><h1>Plans</h1></body></html>"
	for slug, visibility := range map[string]string{"plans": "public", "team": "members"} {
		if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: slug, Visibility: visibility, Review: true,
			Files: []api.FileInput{{Path: "index.html", Content: page}}}); err != nil {
			t.Fatal(err)
		}
	}
	b := newBrowser(t, addr)
	b.signInWithKey(b.follow(b.get("http://team.localhost/"), "the members page without access"), key)

	const host = "http://plans.localhost"
	ask := b.follow(b.get(host+"/.kazari/review/signin?path=/"), "the layer's sign-in")
	asked := b.get(ask)
	if asked.status != http.StatusOK || asked.header.Get("Location") != "" || !strings.Contains(asked.body, `name="confirm"`) ||
		!strings.Contains(asked.body, "http://plans.localhost") {
		t.Fatalf("GET %s signed in = %d to %q, want 200 and the page that asks, naming the site: %s",
			ask, asked.status, asked.header.Get("Location"), truncate(asked.body))
	}
	if me := decode[layerMe](t, b.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me before continuing"); me.Viewer.Kind != "guest" {
		t.Errorf("me before continuing = %+v, want a guest", me.Viewer)
	}

	u, err := url.Parse(ask)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	callback := b.follow(b.send(http.MethodPost, "http://mcp.localhost/oauth/signin", url.Values{
		"confirm": {"1"}, "host": {q.Get("host")}, "path": {q.Get("path")}, "nonce": {q.Get("nonce")},
	}, http.Header{"Origin": {"http://mcp.localhost"}}), "continuing")
	b.follow(b.get(callback), "callback")
	if me := decode[layerMe](t, b.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me after continuing"); me.Viewer.Kind != "member" || me.Viewer.Handle != "peter" {
		t.Errorf("me after continuing = %+v, want the member peter", me.Viewer)
	}
}

// A sign-in made with an API key comments only as far as the key may: one
// without artifacts:review opens the page and none of its comments.
func TestReviewKeySignInWithoutReview(t *testing.T) {
	addr, admin, user, _ := withMember(t, testConfig(t))
	ctx := t.Context()
	reader, err := admin.IssueKey(ctx, "peter", api.IssueKeyRequest{Label: "screenshots", Scopes: []string{auth.ScopeRead}})
	if err != nil {
		t.Fatal(err)
	}
	const page = "<!doctype html><html><body><h1>Team</h1></body></html>"
	const host = "http://team.localhost"
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "team", Visibility: "members", Review: true,
		Files: []api.FileInput{{Path: "index.html", Content: page}}}); err != nil {
		t.Fatal(err)
	}
	b := newBrowser(t, addr)
	signIn := b.follow(b.get(host+"/"), "the page without access")
	b.signInWithKey(signIn, reader.Key)
	if got := b.get(host + "/"); got.status != http.StatusOK {
		t.Errorf("the page once signed in with a read-only key: status %d, want 200", got.status)
	}
	for _, path := range []string{"/.kazari/review/me", "/.kazari/review/threads"} {
		if got := b.call(http.MethodGet, host+path, ""); got.status != http.StatusForbidden || strings.Contains(got.body, "peter") {
			t.Errorf("GET %s signed in with a read-only key = %d %s, want 403 without the member", path, got.status, got.body)
		}
	}
	const thread = `{"file":"index.html","anchor":{"kind":"page"},"body":"Looks good."}`
	wantStatus(t, b.call(http.MethodPost, host+"/.kazari/review/threads", thread), http.StatusForbidden, "a thread signed in with a read-only key")
	if list, err := user.ListComments(ctx, "team", apiclient.CommentParams{}); err != nil || len(list.Items) != 0 {
		t.Errorf("the threads = %+v, %v; want none", list, err)
	}
}
