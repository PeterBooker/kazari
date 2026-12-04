package app_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/audit"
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
		Review        string `json:"review"`
		VersionReview string `json:"version_review"`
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

// The comment layer's own requests, by a member and by a guest who types a
// name: what each may write, what each is told they may do, and how the
// same comments read over the API.
func TestReviewLayerEndToEnd(t *testing.T) {
	in := start(t, testConfig(t))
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
	const page = "<!doctype html><html><body><h1>Plans</h1><p>Team plan, billed yearly.</p></body></html>"
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "plans", Files: []api.FileInput{{Path: "index.html", Content: page}}}); err != nil {
		t.Fatal(err)
	}
	const host = "http://plans--review.localhost"

	member := newBrowser(t, addr)
	member.signInWithKey(member.follow(member.get(host+"/"), "navigation"), issued.Key)
	served := member.get(host + "/")
	const script = `<script src="/.kazari/review.js" defer data-kazari-file="index.html"></script>`
	if want := strings.Replace(page, "</body>", script+"</body>", 1); served.body != want {
		t.Fatalf("the review host serves %q, want %q", served.body, want)
	}
	if csp := served.header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "connect-src 'self'") {
		t.Errorf("the review host's policy = %q, want it to let the layer load and call home", csp)
	}
	if js := member.get(host + "/.kazari/review.js"); js.status != http.StatusOK || !strings.HasPrefix(js.header.Get("Content-Type"), "text/javascript") {
		t.Errorf("the layer's script: %d, Content-Type %q", js.status, js.header.Get("Content-Type"))
	}

	me := decode[layerMe](t, member.call(http.MethodGet, host+"/.kazari/review/me", ""), http.StatusOK, "me as a member")
	if me.Slug != "plans" || me.Version != 1 || me.LatestVersion != 1 || me.Viewer.Kind != "member" || me.Viewer.Handle != "peter" || !me.Viewer.Moderator ||
		me.Review != host+"/" || me.VersionReview != "http://plans--v{n}--review.localhost/" {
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
	in := start(t, testConfig(t))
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
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "plans", Files: []api.FileInput{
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

	b := newBrowser(t, addr)
	b.signInWithKey(b.follow(b.get("http://plans--review.localhost/"), "navigation"), issued.Key)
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
	}](t, b.call(http.MethodGet, "http://plans--review.localhost/.kazari/review/threads", ""), http.StatusOK, "threads on the new version")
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
