package site

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/views"
)

func TestBodyEnd(t *testing.T) {
	for _, tt := range []struct {
		name string
		html string
		want int
	}{
		{"a page", "<html><body><p>x</p></body></html>", 20},
		{"upper case and a space", "<BODY>x</BODY ></HTML>", 7},
		{"the last of two", "<body>a</body><p>late</p></body>", 25},
		{"none", "<p>no body tag</p>", -1},
		{"nothing", "", -1},
		{"in a script string", `<body><script>var s = "</body>";</script><p>x</p>`, -1},
		{"in a script, then a real one", `<body><script>var s = "</body>";</script></body>`, 41},
		{"in a comment", "<body>x<!-- </body> -->y", -1},
		{"ends inside a comment", "<body>x</body><!-- never closed </body>", 7},
		{"in a text area", "<body><textarea></body></textarea>", -1},
		{"in a style", "<style>a::after { content: '</body>' }</style>", -1},
		{"in a title", "<title></body></title><body></body>", 28},
		{"the start tag alone", "<body><p>x", -1},
		{"with an attribute", `<p>x</p></body class="x">`, 8},
		{"not a body tag", "<p>x</p></bodyguard></tbody>", -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := bodyEnd(strings.NewReader(tt.html))
			if err != nil || got != int64(tt.want) {
				t.Errorf("bodyEnd(%q) = %d, %v; want %d", tt.html, got, err, tt.want)
			}
		})
	}
}

// noReviews stands for the comments of a review host whose pages a test
// asks for: serving a page calls none of it.
type noReviews struct{ Reviews }

func (fx *fixture) addReviewed(t *testing.T) {
	t.Helper()
	fx.add(t, "plans", 40, 1, map[string]string{artifact.MetaIndexable: "true", artifact.MetaCSP: "connect-src https://api.example.com"}, []testFile{
		{"index.html", "text/html", "<!doctype html><html><body><h1>Plans</h1></body></html>"},
		{"bare.html", "text/html", "<p>no body tag"},
		{"about.html", "text/html; charset=iso-8859-1", "<body>about</body>"},
		{"404.html", "text/html", "<body>plans 404</body>"},
		{"notes.md", "text/markdown; charset=utf-8", "# Notes\n\nSome *text*.\n"},
		{"app.js", "application/javascript", "console.log('</body>')"},
		{"data.json", "application/json", `{"html":"</body>"}`},
		{"_headers", "text/plain", "/*\n  Cache-Control: public, max-age=600\n  Access-Control-Allow-Origin: *\n  Link: </style.css>; rel=preload; as=style\n"},
	})
}

func TestReviewHostAddsTheScript(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	g := &fakeGate{allow: true}
	h := fx.handler(Options{Gate: g, Reviews: noReviews{}, DefaultCSP: "default-src 'none'; script-src https://cdn.test; frame-ancestors 'none'",
		AllowCSPOverride: true, URL: func(label string) string { return "https://" + label + ".art.test/" }})
	script := func(file string) string {
		return `<script src="/.kazari/review.js" defer data-kazari-file="` + file + `"></script>`
	}

	for _, tt := range []struct {
		name, target, want string
		status             int
	}{
		{"a page", "/", "<!doctype html><html><body><h1>Plans</h1>" + script("index.html") + "</body></html>", 200},
		{"a page by its clean address", "/about", "<body>about" + script("about.html") + "</body>", 200},
		{"a page without a body tag", "/bare.html", "<p>no body tag" + script("bare.html"), 200},
		{"the 404 page", "/nope", "<body>plans 404" + script("404.html") + "</body>", 404},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, "plans--review.art.test", tt.target, browser)
			if rec.Code != tt.status || rec.Body.String() != tt.want {
				t.Fatalf("GET %s on the review host = %d %q; want %d %q", tt.target, rec.Code, rec.Body.String(), tt.status, tt.want)
			}
			if got, want := rec.Header().Get("Content-Length"), len(tt.want); got != strconv.Itoa(want) {
				t.Errorf("Content-Length = %s, want %d", got, want)
			}
			checkHeaders(t, rec, map[string]string{
				"Cache-Control": cacheGated, "X-Robots-Tag": "noindex", "Content-Encoding": "", "Accept-Ranges": "",
				"Cross-Origin-Resource-Policy": "same-origin", "Access-Control-Allow-Origin": "",
				"Content-Security-Policy": "default-src 'none'; script-src https://cdn.test 'self'; frame-ancestors 'none'; " +
					"connect-src https://api.example.com 'self'; style-src 'self'",
			})
		})
	}

	t.Run("its own headers but the cache's and the other origins'", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "plans--v1--review.art.test", "/", browser)
		if got := rec.Header().Values("Link"); len(got) != 1 || got[0] != "</style.css>; rel=preload; as=style" {
			t.Errorf("Link on the review host of a version = %q, want the page's own alone, with no canonical address", got)
		}
		if own := do(t, h, http.MethodGet, "plans--v1.art.test", "/", browser); !strings.Contains(strings.Join(own.Header().Values("Link"), ", "), `rel="canonical"`) {
			t.Errorf("Link on the version's own host = %q, want the canonical address too", own.Header().Values("Link"))
		}
	})

	t.Run("a page keeps its charset", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "plans--review.art.test", "/about.html", nil)
		if got := rec.Header().Get("Content-Type"); got != "text/html; charset=iso-8859-1" {
			t.Errorf("Content-Type = %q", got)
		}
	})

	t.Run("other files are sent as stored", func(t *testing.T) {
		for target, want := range map[string]string{"/app.js": "console.log('</body>')", "/data.json": `{"html":"</body>"}`} {
			rec := do(t, h, http.MethodGet, "plans--review.art.test", target, nil)
			if rec.Code != 200 || rec.Body.String() != want {
				t.Errorf("GET %s on the review host = %d %q, want the file as stored", target, rec.Code, rec.Body.String())
			}
		}
		rec := do(t, h, http.MethodGet, "plans--review.art.test", "/notes.md", nil)
		if rec.Body.String() != "# Notes\n\nSome *text*.\n" {
			t.Errorf("a Markdown file fetched as a file = %q, want it as stored", rec.Body.String())
		}
	})

	t.Run("a Markdown page", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "plans--review.art.test", "/notes.md", browser)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, "<em>text</em>") || !strings.Contains(body, script("notes.md")+"</body>") ||
			strings.Count(body, "review.js") != 1 {
			t.Errorf("a Markdown page on the review host = %d, with the script before </body> %v", rec.Code, strings.Contains(body, script("notes.md")+"</body>"))
		}
		plain := do(t, h, http.MethodGet, "plans.art.test", "/notes.md", browser)
		if rec.Header().Get("ETag") == plain.Header().Get("ETag") || strings.Contains(plain.Body.String(), "review.js") {
			t.Error("the Markdown page of the review host and of the page's own host share an ETag, or the script")
		}
	})

	t.Run("the page's own host is untouched", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "plans.art.test", "/", browser)
		if strings.Contains(rec.Body.String(), "review.js") || rec.Header().Get("Cache-Control") != "public, max-age=600" ||
			strings.Contains(rec.Header().Get("Content-Security-Policy"), "'self'") {
			t.Errorf("the page's own host: body %q, headers %v", rec.Body.String(), rec.Header())
		}
		reviewed := do(t, h, http.MethodGet, "plans--review.art.test", "/", browser)
		if rec.Header().Get("ETag") == reviewed.Header().Get("ETag") {
			t.Errorf("both hosts answer with the ETag %s for different bytes", rec.Header().Get("ETag"))
		}
	})

	t.Run("validators", func(t *testing.T) {
		first := do(t, h, http.MethodGet, "plans--review.art.test", "/", browser)
		etag := first.Header().Get("ETag")
		again := do(t, h, http.MethodGet, "plans--review.art.test", "/", http.Header{"If-None-Match": {etag}})
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("Cache-Control") != cacheGated {
			t.Errorf("a revalidation with the review page's ETag = %d with %d bytes, want 304 and none", again.Code, again.Body.Len())
		}
		stored := `"` + fx.hash("plans", 1, "index.html") + `"`
		if rec := do(t, h, http.MethodGet, "plans--review.art.test", "/", http.Header{"If-None-Match": {stored}}); rec.Code != 200 {
			t.Errorf("a revalidation with the stored page's ETag = %d, want the review page in full", rec.Code)
		}
		head := do(t, h, http.MethodHead, "plans--review.art.test", "/", nil)
		if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != first.Header().Get("Content-Length") {
			t.Errorf("HEAD = %d with %d bytes, Content-Length %s", head.Code, head.Body.Len(), head.Header().Get("Content-Length"))
		}
		ranged := do(t, h, http.MethodGet, "plans--review.art.test", "/", http.Header{"Range": {"bytes=0-3"}})
		if ranged.Code != 200 || ranged.Body.String() != first.Body.String() {
			t.Errorf("a range request = %d %q, want the whole page", ranged.Code, ranged.Body.String())
		}
	})

	t.Run("nobody", func(t *testing.T) {
		g.allow = false
		defer func() { g.allow = true }()
		rec := do(t, h, http.MethodGet, "plans--review.art.test", "/", browser)
		if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "Plans") {
			t.Errorf("a public page's review host without access = %d %q, want the gate's refusal", rec.Code, rec.Body.String())
		}
	})

	checkClosed(t, fx)
}

func TestReviewHostNeedsReviews(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	for name, opts := range map[string]Options{
		"without the comments": {Gate: &fakeGate{allow: true}},
		"without a gate":       {Reviews: noReviews{}},
	} {
		h := fx.handler(opts)
		for _, host := range []string{"plans--review.art.test", "plans--v1--review.art.test"} {
			for _, target := range []string{"/", ReviewScriptPath, reviewMeRoute} {
				if rec := do(t, h, http.MethodGet, host, target, browser); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Plans") {
					t.Errorf("%s: GET %s%s = %d, want 404", name, host, target, rec.Code)
				}
			}
		}
	}
}

func TestReviewAssets(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g, Reviews: noReviews{}})
	for target, contentType := range map[string]string{ReviewScriptPath: "text/javascript; charset=utf-8", ReviewStylePath: "text/css; charset=utf-8"} {
		rec := do(t, h, http.MethodGet, "plans--review.art.test", target, nil)
		if rec.Code != 200 || rec.Body.Len() == 0 {
			t.Fatalf("GET %s without access = %d with %d bytes, want the file", target, rec.Code, rec.Body.Len())
		}
		checkHeaders(t, rec, map[string]string{"Content-Type": contentType, "Cache-Control": "no-cache", "X-Content-Type-Options": "nosniff",
			"Cross-Origin-Resource-Policy": "same-origin"})
		etag := rec.Header().Get("ETag")
		if again := do(t, h, http.MethodGet, "plans--review.art.test", target, http.Header{"If-None-Match": {etag}}); again.Code != http.StatusNotModified {
			t.Errorf("a revalidation of %s = %d, want 304", target, again.Code)
		}
		if post := do(t, h, http.MethodPost, "plans--review.art.test", target, nil); post.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d, want 405", target, post.Code)
		}
		// On the page's own host the path is the gate's, as every reserved one.
		if rec := do(t, h, http.MethodGet, "plans.art.test", target, nil); rec.Body.String() != "reserved for plans" {
			t.Errorf("GET %s on the page's own host = %q, want it left to the gate", target, rec.Body.String())
		}
	}
	if len(g.allowed) != 0 {
		t.Errorf("the files of the layer asked the gate %d times, want none", len(g.allowed))
	}
}

// recordedReviews answers the calls of the endpoints a test makes and
// counts the writes.
type recordedReviews struct {
	Reviews
	mu     sync.Mutex
	opened []review.OpenRequest
	actors []review.Actor
	// next is the cursor List answers with, and seen who MarkSeen was
	// asked for.
	next string
	seen []string
}

func (f *recordedReviews) List(_ context.Context, _ review.Actor, q review.Query) (review.Page, error) {
	return review.Page{Threads: []review.Thread{{Slug: q.Slug, Number: 1, Path: "index.html", Anchor: review.Anchor{Kind: review.AnchorPage}}},
		NextCursor: f.next}, nil
}

func (f *recordedReviews) MarkSeen(_ context.Context, actor review.Actor, slug string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, actor.Handle+" "+slug)
	return nil
}

func (f *recordedReviews) Standing(context.Context, review.Actor, string) (review.Standing, error) {
	return review.Standing{PublishedVersion: 1, LatestVersion: 1}, nil
}

func (f *recordedReviews) Open(_ context.Context, actor review.Actor, req review.OpenRequest) (*review.Thread, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, req)
	f.actors = append(f.actors, actor)
	return &review.Thread{Slug: req.Slug, Number: len(f.opened), Version: req.Version, Path: req.Path, Anchor: *req.Anchor}, nil
}

func (f *recordedReviews) Guest(context.Context, string, string) (*review.Guest, error) {
	return nil, review.ErrGuestNotFound
}

func (f *recordedReviews) MaxBody() int { return review.DefaultMaxBody }

func post(t *testing.T, h http.Handler, host, target, body string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Host = host
	req.RemoteAddr = "203.0.113.9:4000"
	req.Header.Set("Origin", "https://"+host)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		if v == nil {
			req.Header.Del(k)
			continue
		}
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestReviewWritesAreChecked(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	var clock sync.Mutex
	tick := func() time.Time {
		clock.Lock()
		defer clock.Unlock()
		return now
	}
	reviews := &recordedReviews{}
	g := &fakeGate{allow: true}
	h := fx.handler(Options{Gate: g, Reviews: reviews, Now: tick,
		ReviewWrites: ratelimit.New(ReviewWritesPerMinute, ratelimit.Options{Now: tick, Scope: ratelimit.ScopeIP})})
	const host, body = "plans--review.art.test", `{"file":"index.html","anchor":{"kind":"page"},"body":"Looks good."}`

	for name, tt := range map[string]struct {
		header http.Header
		body   string
		status int
		code   string
	}{
		"another site's origin":   {http.Header{"Origin": {"https://evil.example"}}, body, 403, "forbidden"},
		"a sibling artifact":      {http.Header{"Origin": {"https://other--review.art.test"}}, body, 403, "forbidden"},
		"no origin":               {http.Header{"Origin": nil}, body, 403, "forbidden"},
		"an opaque origin":        {http.Header{"Origin": {"null"}}, body, 403, "forbidden"},
		"a form's content type":   {http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, body, 415, "invalid_argument"},
		"plain text":              {http.Header{"Content-Type": {"text/plain"}}, body, 415, "invalid_argument"},
		"no content type":         {http.Header{"Content-Type": nil}, body, 415, "invalid_argument"},
		"what is not JSON":        {nil, "file=index.html", 422, "invalid_argument"},
		"a field the route lacks": {nil, `{"file":"index.html","body":"x","admin":true}`, 422, "invalid_argument"},
		"a body over the limit":   {nil, `{"file":"index.html","body":"` + strings.Repeat("x", maxReviewBody) + `"}`, 413, "too_large"},
	} {
		rec := post(t, h, host, reviewThreadsRoute, tt.body, tt.header)
		if rec.Code != tt.status || !strings.Contains(rec.Body.String(), `"code":"`+tt.code+`"`) {
			t.Errorf("a write with %s = %d %s; want %d %s", name, rec.Code, rec.Body.String(), tt.status, tt.code)
		}
	}
	if len(reviews.opened) != 0 {
		t.Fatalf("%d refused writes reached the comments", len(reviews.opened))
	}

	rec := post(t, h, host, reviewThreadsRoute, body, http.Header{"Content-Type": {"application/json; charset=utf-8"}})
	if rec.Code != http.StatusCreated || len(reviews.opened) != 1 {
		t.Fatalf("a write from the page itself = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if got := reviews.opened[0]; got.Slug != "plans" || got.Version != 1 || got.Path != "index.html" || got.Body != "Looks good." || got.Anchor.Kind != review.AnchorPage {
		t.Errorf("the write reached the comments as %+v", got)
	}
	if a := reviews.actors[0]; a.Handle != "alice" || a.Kind != review.AuthorMember || !a.Browser || a.Admin {
		t.Errorf("a member's write is by %+v, want alice as a member in a browser", a)
	}
	checkHeaders(t, rec, map[string]string{"Content-Type": "application/json; charset=utf-8", "Cache-Control": "no-store",
		"Cross-Origin-Resource-Policy": "same-origin"})

	// Twenty writes a minute from one address. A write refused for its
	// origin or content type costs nothing; the three above that were
	// read and found wanting, and the one that was written, cost one each.
	for i := 4; i < ReviewWritesPerMinute; i++ {
		if rec := post(t, h, host, reviewThreadsRoute, body, nil); rec.Code != http.StatusCreated {
			t.Fatalf("write %d within the minute = %d %s, want 201", i+1, rec.Code, rec.Body.String())
		}
	}
	limited := post(t, h, host, reviewThreadsRoute, body, nil)
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" || !strings.Contains(limited.Body.String(), `"code":"rate_limited"`) {
		t.Errorf("write %d within the minute = %d %s, Retry-After %q; want 429", ReviewWritesPerMinute+1, limited.Code, limited.Body.String(), limited.Header().Get("Retry-After"))
	}
	other := httptest.NewRequest(http.MethodPost, reviewThreadsRoute, strings.NewReader(body))
	other.Host, other.RemoteAddr = host, "198.51.100.7:4000"
	other.Header.Set("Origin", "https://"+host)
	other.Header.Set("Content-Type", "application/json")
	fromElsewhere := httptest.NewRecorder()
	h.ServeHTTP(fromElsewhere, other)
	if fromElsewhere.Code != http.StatusCreated {
		t.Errorf("a write from another address meanwhile = %d, want 201", fromElsewhere.Code)
	}
	if rec := do(t, h, http.MethodGet, host, reviewMeRoute, nil); rec.Code != 200 {
		t.Errorf("a read while the address is limited = %d, want 200", rec.Code)
	}
	clock.Lock()
	now = now.Add(time.Minute)
	clock.Unlock()
	if rec := post(t, h, host, reviewThreadsRoute, body, nil); rec.Code != http.StatusCreated {
		t.Errorf("a write a minute later = %d %s, want 201", rec.Code, rec.Body.String())
	}
}

func TestReviewEndpointsNeedAViewer(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	reviews := &recordedReviews{}
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g, Reviews: reviews})
	const host = "plans--review.art.test"

	for _, access := range []views.Access{{}, {Via: views.ViaKey, Handle: "ci"}, {Via: views.ViaPublic}} {
		g.viewer = access
		if rec := do(t, h, http.MethodGet, host, reviewMeRoute, nil); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"code":"unauthorized"`) {
			t.Errorf("GET me as %+v = %d %s, want 401", access, rec.Code, rec.Body.String())
		}
		if rec := post(t, h, host, reviewThreadsRoute, `{"file":"index.html","anchor":{"kind":"page"},"body":"x"}`, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("POST threads as %+v = %d, want 401", access, rec.Code)
		}
	}
	if len(reviews.opened) != 0 {
		t.Errorf("%d writes without a viewer reached the comments", len(reviews.opened))
	}

	g.viewer = views.Access{Via: views.ViaShareLink, Link: "ab2cd3ef", LinkLabel: "Acme", MayComment: true}
	rec := do(t, h, http.MethodGet, host, reviewMeRoute, nil)
	body, _ := io.ReadAll(rec.Body)
	for _, want := range []string{`"slug":"plans"`, `"version":1`, `"kind":"guest"`, `"name":""`, `"link":"Acme"`, `"moderator":false`,
		`"body":4096`, `"name":60`, `"quote":1024`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("GET me as the holder of a comment link lacks %s: %s", want, body)
		}
	}
	for target, method := range map[string]string{reviewMeRoute: http.MethodPost, reviewGuestRoute: http.MethodGet,
		ReviewPrefix + "threads/1/comments": http.MethodGet, ReviewPrefix + "comments/1": http.MethodGet} {
		if rec := do(t, h, method, host, target, nil); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") == "" {
			t.Errorf("%s %s = %d with Allow %q, want 405", method, target, rec.Code, rec.Header().Get("Allow"))
		}
	}
	for _, target := range []string{ReviewPrefix, ReviewPrefix + "nothing", ReviewPrefix + "threads/1", ReviewPrefix + "threads/1/comments/2"} {
		if rec := do(t, h, http.MethodGet, host, target, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, rec.Code)
		}
	}
}

// A reader has seen an artifact's comments once the layer has been given
// the last page of them.
func TestReviewThreadsAreMarkedSeen(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	reviews := &recordedReviews{next: "more"}
	h := fx.handler(Options{Gate: &fakeGate{allow: true}, Reviews: reviews})
	const host = "plans--review.art.test"

	if rec := do(t, h, http.MethodGet, host, reviewThreadsRoute, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"next":"more"`) {
		t.Fatalf("GET threads = %d %s, want a page with a cursor", rec.Code, rec.Body.String())
	}
	if len(reviews.seen) != 0 {
		t.Errorf("a page with more to come marked %v as seen", reviews.seen)
	}
	reviews.next = ""
	if rec := do(t, h, http.MethodGet, host, reviewThreadsRoute+"?cursor=more", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET the last page of threads = %d %s", rec.Code, rec.Body.String())
	}
	if diff := cmp.Diff([]string{"alice plans"}, reviews.seen); diff != "" {
		t.Errorf("seen after the last page (-want +got):\n%s", diff)
	}
}
