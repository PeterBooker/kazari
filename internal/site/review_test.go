package site

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/review"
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
	fx.res.latest["plans"].Review = true
}

func TestReviewAddsTheScript(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	g := &fakeGate{allow: true}
	h := fx.handler(Options{Gate: g, Reviews: noReviews{}, DefaultCSP: "default-src 'none'; script-src https://cdn.test; frame-ancestors 'none'",
		AllowCSPOverride: true, URL: func(label string) string { return "https://" + label + ".art.test/" }})
	script := func(file string) string {
		return `<script src="/.kazari/review.js" defer data-kazari-file="` + file + `"></script>`
	}

	// The page's own _headers file sets the other origins of its files, not of
	// the 404 page. Its cache gives way to the layer, which is asked for again
	// on every load.
	own := map[string]string{"Cache-Control": "public, no-cache", "X-Robots-Tag": "", "Access-Control-Allow-Origin": "*"}
	missing := map[string]string{"Cache-Control": cacheLatest, "X-Robots-Tag": "noindex", "Access-Control-Allow-Origin": ""}
	for _, tt := range []struct {
		name, target, want string
		status             int
		headers            map[string]string
	}{
		{"a page", "/", "<!doctype html><html><body><h1>Plans</h1>" + script("index.html") + "</body></html>", 200, own},
		{"a page by its clean address", "/about", "<body>about" + script("about.html") + "</body>", 200, own},
		{"a page without a body tag", "/bare.html", "<p>no body tag" + script("bare.html"), 200, own},
		{"the 404 page", "/nope", "<body>plans 404" + script("404.html") + "</body>", 404, missing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, "plans.art.test", tt.target, browser)
			if rec.Code != tt.status || rec.Body.String() != tt.want {
				t.Fatalf("GET %s with review on = %d %q; want %d %q", tt.target, rec.Code, rec.Body.String(), tt.status, tt.want)
			}
			if got, want := rec.Header().Get("Content-Length"), len(tt.want); got != strconv.Itoa(want) {
				t.Errorf("Content-Length = %s, want %d", got, want)
			}
			checkHeaders(t, rec, tt.headers)
			checkHeaders(t, rec, map[string]string{
				"Content-Encoding": "", "Accept-Ranges": "", "Cross-Origin-Resource-Policy": "",
				"Content-Security-Policy": "default-src 'none'; script-src https://cdn.test https://plans.art.test/.kazari/review.js; frame-ancestors 'none'; " +
					"connect-src https://api.example.com https://plans.art.test/.kazari/review/; style-src https://plans.art.test/.kazari/review.css",
			})
		})
	}

	t.Run("a version's own address", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "plans--v1.art.test", "/", browser)
		if !strings.Contains(rec.Body.String(), script("index.html")) {
			t.Errorf("GET / on the version's host = %q, want the script", rec.Body.String())
		}
		if link := strings.Join(rec.Header().Values("Link"), ", "); !strings.Contains(link, "rel=preload") || !strings.Contains(link, `rel="canonical"`) {
			t.Errorf("Link on the version's host = %q, want the page's own and the canonical address", link)
		}
	})

	t.Run("a page keeps its charset", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "plans.art.test", "/about.html", nil)
		if got := rec.Header().Get("Content-Type"); got != "text/html; charset=iso-8859-1" {
			t.Errorf("Content-Type = %q", got)
		}
	})

	t.Run("other files are sent as stored", func(t *testing.T) {
		for target, want := range map[string]string{"/app.js": "console.log('</body>')", "/data.json": `{"html":"</body>"}`} {
			rec := do(t, h, http.MethodGet, "plans.art.test", target, nil)
			if rec.Code != 200 || rec.Body.String() != want {
				t.Errorf("GET %s with review on = %d %q, want the file as stored", target, rec.Code, rec.Body.String())
			}
		}
		rec := do(t, h, http.MethodGet, "plans.art.test", "/notes.md", nil)
		if rec.Body.String() != "# Notes\n\nSome *text*.\n" {
			t.Errorf("a Markdown file fetched as a file = %q, want it as stored", rec.Body.String())
		}
	})

	t.Run("a Markdown page", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "plans.art.test", "/notes.md", browser)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, "<em>text</em>") || !strings.Contains(body, script("notes.md")+"</body>") ||
			strings.Count(body, "review.js") != 1 {
			t.Errorf("a Markdown page with review on = %d, with the script before </body> %v", rec.Code, strings.Contains(body, script("notes.md")+"</body>"))
		}
		fx.res.latest["plans"].Review = false
		defer func() { fx.res.latest["plans"].Review = true }()
		plain := do(t, h, http.MethodGet, "plans.art.test", "/notes.md", browser)
		if rec.Header().Get("ETag") == plain.Header().Get("ETag") || strings.Contains(plain.Body.String(), "review.js") {
			t.Error("the Markdown page with review on and with it off share an ETag, or the script")
		}
	})

	t.Run("with review off the page is untouched", func(t *testing.T) {
		reviewed := do(t, h, http.MethodGet, "plans.art.test", "/", browser)
		fx.res.latest["plans"].Review = false
		defer func() { fx.res.latest["plans"].Review = true }()
		rec := do(t, h, http.MethodGet, "plans.art.test", "/", browser)
		if strings.Contains(rec.Body.String(), "review.js") || strings.Contains(rec.Header().Get("Content-Security-Policy"), "review") {
			t.Errorf("the page with review off: body %q, policy %q", rec.Body.String(), rec.Header().Get("Content-Security-Policy"))
		}
		if rec.Header().Get("ETag") == reviewed.Header().Get("ETag") {
			t.Errorf("the page answers with the ETag %s with review on and off, for different bytes", rec.Header().Get("ETag"))
		}
	})

	t.Run("validators", func(t *testing.T) {
		first := do(t, h, http.MethodGet, "plans.art.test", "/", browser)
		etag := first.Header().Get("ETag")
		again := do(t, h, http.MethodGet, "plans.art.test", "/", http.Header{"If-None-Match": {etag}})
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("Cache-Control") != first.Header().Get("Cache-Control") {
			t.Errorf("a revalidation with the page's ETag = %d with %d bytes and Cache-Control %q, want 304, none and the page's",
				again.Code, again.Body.Len(), again.Header().Get("Cache-Control"))
		}
		stored := `"` + fx.hash("plans", 1, "index.html") + `"`
		if rec := do(t, h, http.MethodGet, "plans.art.test", "/", http.Header{"If-None-Match": {stored}}); rec.Code != 200 {
			t.Errorf("a revalidation with the stored page's ETag = %d, want the page with the script in full", rec.Code)
		}
		head := do(t, h, http.MethodHead, "plans.art.test", "/", nil)
		if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != first.Header().Get("Content-Length") {
			t.Errorf("HEAD = %d with %d bytes, Content-Length %s", head.Code, head.Body.Len(), head.Header().Get("Content-Length"))
		}
		ranged := do(t, h, http.MethodGet, "plans.art.test", "/", http.Header{"Range": {"bytes=0-3"}})
		if ranged.Code != 200 || ranged.Body.String() != first.Body.String() {
			t.Errorf("a range request = %d %q, want the whole page", ranged.Code, ranged.Body.String())
		}
	})

	t.Run("nobody, on a members page", func(t *testing.T) {
		g.allow = false
		fx.res.latest["plans"].Visibility = artifact.Members
		defer func() { g.allow, fx.res.latest["plans"].Visibility = true, artifact.Public }()
		rec := do(t, h, http.MethodGet, "plans.art.test", "/", browser)
		if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "Plans") {
			t.Errorf("a members page under review without access = %d %q, want the gate's refusal", rec.Code, rec.Body.String())
		}
	})

	checkClosed(t, fx)
}

// Under an instance policy that shuts everything, a page under review may load
// the layer's two files and call its endpoints, and the other files stay shut
// out.
func TestReviewPolicyNamesTheLayer(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	h := fx.handler(Options{Gate: &fakeGate{allow: true}, Reviews: noReviews{}, DefaultCSP: "default-src 'none'",
		URL: func(label string) string { return "https://" + label + ".art.test/" }})

	for _, tt := range []struct {
		name, host, target, want string
	}{
		{"a page", "plans.art.test", "/", "default-src 'none'; script-src https://plans.art.test/.kazari/review.js; " +
			"style-src https://plans.art.test/.kazari/review.css; connect-src https://plans.art.test/.kazari/review/"},
		{"a page on a version's host", "plans--v1.art.test", "/", "default-src 'none'; script-src https://plans--v1.art.test/.kazari/review.js; " +
			"style-src https://plans--v1.art.test/.kazari/review.css; connect-src https://plans--v1.art.test/.kazari/review/"},
		{"the 404 page", "plans.art.test", "/nope", "default-src 'none'; script-src https://plans.art.test/.kazari/review.js; " +
			"style-src https://plans.art.test/.kazari/review.css; connect-src https://plans.art.test/.kazari/review/"},
		{"a script", "plans.art.test", "/app.js", "default-src 'none'"},
		{"data", "plans.art.test", "/data.json", "default-src 'none'"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, tt.host, tt.target, browser)
			if got := rec.Header().Get("Content-Security-Policy"); got != tt.want {
				t.Errorf("GET %s%s with review on: Content-Security-Policy = %q, want %q", tt.host, tt.target, got, tt.want)
			}
		})
	}

	t.Run("a revalidation", func(t *testing.T) {
		first := do(t, h, http.MethodGet, "plans.art.test", "/", browser)
		again := do(t, h, http.MethodGet, "plans.art.test", "/", http.Header{"If-None-Match": {first.Header().Get("ETag")}})
		if got, want := again.Header().Get("Content-Security-Policy"), first.Header().Get("Content-Security-Policy"); again.Code != http.StatusNotModified || got != want {
			t.Errorf("a revalidation of the page = %d with Content-Security-Policy %q, want 304 with %q", again.Code, got, want)
		}
	})
}

func TestReviewNeedsReviews(t *testing.T) {
	for name, opts := range map[string]Options{
		"without the comments": {Gate: &fakeGate{allow: true}},
		"without a gate":       {Reviews: noReviews{}},
	} {
		fx := newFixture(t)
		fx.addReviewed(t)
		h := fx.handler(opts)
		for _, host := range []string{"plans.art.test", "plans--v1.art.test"} {
			if rec := do(t, h, http.MethodGet, host, "/", browser); rec.Code != http.StatusOK || rec.Body.String() != "<!doctype html><html><body><h1>Plans</h1></body></html>" {
				t.Errorf("%s: GET %s/ = %d %q, want the page as it was published", name, host, rec.Code, rec.Body.String())
			}
			for _, target := range []string{ReviewScriptPath, reviewMeRoute} {
				rec := do(t, h, http.MethodGet, host, target, browser)
				if strings.Contains(rec.Body.String(), "kazari-review") || strings.Contains(rec.Body.String(), `"slug"`) {
					t.Errorf("%s: GET %s%s = %d %q, want nothing of the layer", name, host, target, rec.Code, rec.Body.String())
				}
			}
		}
	}
}

// Turning review on or off reaches every copy of a page: it is asked for again
// on each load, on its version's address too.
func TestReviewSwitchReachesCachedPages(t *testing.T) {
	const page, script = "<body>notes</body>", `<script src="/.kazari/review.js" defer data-kazari-file="index.html"></script>`
	for _, host := range []string{"notes.art.test", "notes--v1.art.test"} {
		t.Run(host, func(t *testing.T) {
			fx := newFixture(t)
			fx.add(t, "notes", 41, 1, nil, []testFile{{"index.html", "text/html", page}, {"app.css", "text/css", "body{}"},
				{"readme.md", "text/markdown; charset=utf-8", "# Read me\n"}})
			h := fx.handler(Options{Gate: &fakeGate{allow: true}, Reviews: noReviews{}})
			revalidate := func(target, etag string) *httptest.ResponseRecorder {
				return do(t, h, http.MethodGet, host, target, http.Header{"If-None-Match": {etag}, "Accept": {"text/html"}})
			}

			off := do(t, h, http.MethodGet, host, "/", browser)
			if cc := off.Header().Get("Cache-Control"); cc != cacheLatest || off.Body.String() != page {
				t.Fatalf("the page with review off: Cache-Control %q, body %q; want %q and the page as stored", cc, off.Body.String(), cacheLatest)
			}
			if rec := revalidate("/", off.Header().Get("ETag")); rec.Code != http.StatusNotModified {
				t.Errorf("a revalidation with review still off = %d, want 304", rec.Code)
			}
			md := do(t, h, http.MethodGet, host, "/readme.md", browser)
			if cc := md.Header().Get("Cache-Control"); cc != cacheLatest {
				t.Errorf("a Markdown page with review off: Cache-Control %q, want %q", cc, cacheLatest)
			}

			fx.res.latest["notes"].Review = true
			on := revalidate("/", off.Header().Get("ETag"))
			if on.Code != http.StatusOK || on.Body.String() != "<body>notes"+script+"</body>" || on.Header().Get("Cache-Control") != cacheLatest {
				t.Fatalf("a revalidation once review is on = %d %q with Cache-Control %q; want 200, the page with the script and %q",
					on.Code, on.Body.String(), on.Header().Get("Cache-Control"), cacheLatest)
			}
			if rec := revalidate("/", on.Header().Get("ETag")); rec.Code != http.StatusNotModified {
				t.Errorf("a revalidation with review still on = %d, want 304", rec.Code)
			}
			if rec := revalidate("/readme.md", md.Header().Get("ETag")); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "review.js") {
				t.Errorf("a revalidation of the Markdown page once review is on = %d, with the script %v; want 200 with it",
					rec.Code, strings.Contains(rec.Body.String(), "review.js"))
			}

			fx.res.latest["notes"].Review = false
			if rec := revalidate("/", on.Header().Get("ETag")); rec.Code != http.StatusOK || rec.Body.String() != page {
				t.Errorf("a revalidation once review is off again = %d %q, want 200 and the page as stored", rec.Code, rec.Body.String())
			}
		})
	}
}

// Only a version's pages are asked for again, and only where comments are kept;
// other files never change and are kept for good.
func TestVersionFilesStayCached(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "notes", 41, 1, nil, []testFile{{"index.html", "text/html", "<body>notes</body>"}, {"app.css", "text/css", "body{}"}})
	with := fx.handler(Options{Gate: &fakeGate{allow: true}, Reviews: noReviews{}})
	without := fx.handler(Options{Gate: &fakeGate{allow: true}})
	for _, tt := range []struct {
		name, target string
		h            http.Handler
	}{
		{"a stylesheet, with comments", "/app.css", with},
		{"a page, without comments", "/", without},
		{"a stylesheet, without comments", "/app.css", without},
	} {
		if cc := do(t, tt.h, http.MethodGet, "notes--v1.art.test", tt.target, browser).Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("%s: Cache-Control of %s on the version's address = %q, want it kept for good", tt.name, tt.target, cc)
		}
	}
}

func TestReviewAssets(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g, Reviews: noReviews{}})
	for target, contentType := range map[string]string{ReviewScriptPath: "text/javascript; charset=utf-8", ReviewStylePath: "text/css; charset=utf-8"} {
		rec := do(t, h, http.MethodGet, "plans.art.test", target, nil)
		if rec.Code != 200 || rec.Body.Len() == 0 {
			t.Fatalf("GET %s without access = %d with %d bytes, want the file", target, rec.Code, rec.Body.Len())
		}
		checkHeaders(t, rec, map[string]string{"Content-Type": contentType, "Cache-Control": "no-cache", "X-Content-Type-Options": "nosniff",
			"Cross-Origin-Resource-Policy": "same-origin"})
		etag := rec.Header().Get("ETag")
		if again := do(t, h, http.MethodGet, "plans.art.test", target, http.Header{"If-None-Match": {etag}}); again.Code != http.StatusNotModified {
			t.Errorf("a revalidation of %s = %d, want 304", target, again.Code)
		}
		if post := do(t, h, http.MethodPost, "plans.art.test", target, nil); post.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d, want 405", target, post.Code)
		}
	}
	fx.res.latest["plans"].Review = false
	for _, target := range []string{ReviewScriptPath, ReviewStylePath, reviewMeRoute, reviewSignInRoute} {
		if rec := do(t, h, http.MethodGet, "plans.art.test", target, nil); rec.Body.String() != "reserved for plans" {
			t.Errorf("GET %s with review off = %q, want it left to the gate", target, rec.Body.String())
		}
	}
	fx.res.latest["plans"].Review = true
	if len(g.allowed) != 0 {
		t.Errorf("the files of the layer asked the gate %d times, want none", len(g.allowed))
	}
}

type recordedReviews struct {
	Reviews
	mu     sync.Mutex
	opened []review.OpenRequest
	actors []review.Actor
	next   string
	seen   []string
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
	const host, body = "plans.art.test", `{"file":"index.html","anchor":{"kind":"page"},"body":"Looks good."}`

	for name, tt := range map[string]struct {
		header http.Header
		body   string
		status int
		code   string
	}{
		"another site's origin":   {http.Header{"Origin": {"https://evil.example"}}, body, 403, "forbidden"},
		"a sibling artifact":      {http.Header{"Origin": {"https://other.art.test"}}, body, 403, "forbidden"},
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

	// Twenty writes a minute from one address. A write refused for its origin or
	// content type costs nothing; the three read and found wanting, and the one
	// written, cost one each.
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

func TestReviewMeTheme(t *testing.T) {
	tests := []struct {
		name     string
		metadata map[string]string
		want     string
	}{
		{"no key", nil, `"theme":"dark"`},
		{"dark", map[string]string{artifact.MetaReviewTheme: artifact.ReviewThemeDark}, `"theme":"dark"`},
		{"light", map[string]string{artifact.MetaReviewTheme: artifact.ReviewThemeLight}, `"theme":"light"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			fx.add(t, "plans", 40, 1, tt.metadata, []testFile{{"index.html", "text/html", "<!doctype html><html><body><h1>Plans</h1></body></html>"}})
			fx.res.latest["plans"].Review = true
			g := &fakeGate{viewer: gate.Access{Via: gate.ViaMember, Handle: "ana"}}
			h := fx.handler(Options{Gate: g, Reviews: &recordedReviews{}})
			rec := do(t, h, http.MethodGet, "plans.art.test", reviewMeRoute, nil)
			if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, tt.want) {
				t.Errorf("GET me with metadata %v = %d %s, want 200 with %s", tt.metadata, rec.Code, body, tt.want)
			}
		})
	}
}

// Who may open a page may comment on it: anyone on a page that asks for no
// sign-in, otherwise a member or the holder of a link made for comments. A key
// never writes through the page.
func TestReviewEndpointsNeedAViewer(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	reviews := &recordedReviews{}
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g, Reviews: reviews})
	const host = "plans.art.test"
	const thread = `{"file":"index.html","anchor":{"kind":"page"},"body":"x"}`
	member := gate.Access{Via: gate.ViaMember, Handle: "ana"}
	commentLink := gate.Access{Via: gate.ViaShareLink, Link: "ab2cd3ef", LinkLabel: "Acme", MayComment: true}
	readLink := gate.Access{Via: gate.ViaShareLink, Link: "zz2cd3ef", LinkLabel: "Readers"}
	key := gate.Access{Via: gate.ViaKey, Handle: "ci"}

	for _, tt := range []struct {
		name       string
		visibility artifact.Visibility
		access     gate.Access
		kind, link string
	}{
		{"nobody, on a public page", artifact.Public, gate.Access{}, review.AuthorGuest, ""},
		{"nobody, on an unlisted page", artifact.Unlisted, gate.Access{}, review.AuthorGuest, ""},
		{"a member, on a public page", artifact.Public, member, review.AuthorMember, ""},
		{"a comment link, on a public page", artifact.Public, commentLink, review.AuthorGuest, "ab2cd3ef"},
		{"a link without the right, on a public page", artifact.Public, readLink, review.AuthorGuest, ""},
		{"a key, on a public page", artifact.Public, key, "", ""},
		{"nobody, on a members page", artifact.Members, gate.Access{}, "", ""},
		{"a member, on a members page", artifact.Members, member, review.AuthorMember, ""},
		{"a comment link, on a members page", artifact.Members, commentLink, review.AuthorGuest, "ab2cd3ef"},
		{"a link without the right, on a members page", artifact.Members, readLink, "", ""},
		{"a key, on a members page", artifact.Members, key, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx.res.latest["plans"].Visibility = tt.visibility
			g.viewer = tt.access
			reviews.opened, reviews.actors = nil, nil
			me := do(t, h, http.MethodGet, host, reviewMeRoute, nil)
			written := post(t, h, host, reviewThreadsRoute, thread, nil)
			if tt.kind == "" {
				if me.Code != http.StatusUnauthorized || !strings.Contains(me.Body.String(), `"code":"unauthorized"`) {
					t.Errorf("GET me = %d %s, want 401", me.Code, me.Body.String())
				}
				if written.Code != http.StatusUnauthorized || len(reviews.opened) != 0 {
					t.Errorf("POST threads = %d with %d writes reaching the comments, want 401 and none", written.Code, len(reviews.opened))
				}
				return
			}
			if me.Code != http.StatusOK || !strings.Contains(me.Body.String(), `"kind":"`+tt.kind+`"`) {
				t.Errorf("GET me = %d %s, want 200 as a %s", me.Code, me.Body.String(), tt.kind)
			}
			if wantSignIn := tt.kind == review.AuthorGuest && tt.visibility != artifact.Members; strings.Contains(me.Body.String(), `"sign_in":"`+reviewSignInRoute+`"`) != wantSignIn {
				t.Errorf("GET me = %s, with a sign-in %v, want %v", me.Body.String(), !wantSignIn, wantSignIn)
			}
			if written.Code != http.StatusCreated || len(reviews.actors) != 1 {
				t.Fatalf("POST threads = %d %s with %d writes, want 201 and one", written.Code, written.Body.String(), len(reviews.actors))
			}
			a := reviews.actors[0]
			if a.Kind != tt.kind || (a.Guest != nil && a.Guest.LinkPrefix != tt.link) || (a.Guest == nil) != (tt.kind == review.AuthorMember) {
				t.Errorf("the write is by %+v with guest %+v, want a %s of link %q", a, a.Guest, tt.kind, tt.link)
			}
		})
	}
	fx.res.latest["plans"].Visibility = artifact.Public

	// A token the gate makes nothing of is a tool's all the same, never a guest
	// of a page anyone may open.
	g.viewer = gate.Access{}
	for _, token := range []string{"Bearer kzk_unknown", "bearer anything"} {
		if rec := do(t, h, http.MethodGet, host, reviewMeRoute, http.Header{"Authorization": {token}}); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET me on a public page with Authorization %q = %d %s, want 401", token, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, h, http.MethodGet, host, reviewMeRoute, http.Header{"Authorization": {"Basic cHJveHk6cGFzcw=="}}); rec.Code != http.StatusOK {
		t.Errorf("GET me on a public page behind a proxy's password = %d %s, want 200 as a guest", rec.Code, rec.Body.String())
	}

	g.viewer = gate.Access{Via: gate.ViaShareLink, Link: "ab2cd3ef", LinkLabel: "Acme", MayComment: true}
	rec := do(t, h, http.MethodGet, host, reviewMeRoute, nil)
	body, _ := io.ReadAll(rec.Body)
	for _, want := range []string{`"slug":"plans"`, `"version":1`, `"theme":"dark"`, `"kind":"guest"`, `"name":""`, `"link":"Acme"`, `"moderator":false`,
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

func TestReviewThreadsAreMarkedSeen(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	reviews := &recordedReviews{next: "more"}
	h := fx.handler(Options{Gate: &fakeGate{allow: true}, Reviews: reviews})
	const host = "plans.art.test"

	fromPage := http.Header{"Sec-Fetch-Site": {"same-origin"}}
	if rec := do(t, h, http.MethodGet, host, reviewThreadsRoute, fromPage); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"next":"more"`) {
		t.Fatalf("GET threads = %d %s, want a page with a cursor", rec.Code, rec.Body.String())
	}
	if len(reviews.seen) != 0 {
		t.Errorf("a page with more to come marked %v as seen", reviews.seen)
	}
	reviews.next = ""
	for name, header := range map[string]http.Header{
		"no fetch metadata":  nil,
		"a sibling artifact": {"Sec-Fetch-Site": {"same-site"}},
		"another site":       {"Sec-Fetch-Site": {"cross-site"}},
		"a typed address":    {"Sec-Fetch-Site": {"none"}},
	} {
		if rec := do(t, h, http.MethodGet, host, reviewThreadsRoute+"?cursor=more", header); rec.Code != http.StatusOK {
			t.Fatalf("GET the last page of threads from %s = %d %s", name, rec.Code, rec.Body.String())
		}
		if len(reviews.seen) != 0 {
			t.Errorf("GET the last page of threads from %s marked %v as seen, want none", name, reviews.seen)
		}
	}
	if rec := do(t, h, http.MethodGet, host, reviewThreadsRoute+"?cursor=more", fromPage); rec.Code != http.StatusOK {
		t.Fatalf("GET the last page of threads = %d %s", rec.Code, rec.Body.String())
	}
	if diff := cmp.Diff([]string{"alice plans"}, reviews.seen); diff != "" {
		t.Errorf("seen after the last page (-want +got):\n%s", diff)
	}
}

type pagedReviews struct {
	recordedReviews
	threads  []review.Thread
	standing review.Standing
	limits   []int
}

func (f *pagedReviews) List(_ context.Context, _ review.Actor, q review.Query) (review.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = append(f.limits, q.Limit)
	after, _ := strconv.Atoi(q.Cursor)
	var page review.Page
	for _, t := range f.threads {
		if t.Number <= after {
			continue
		}
		if len(page.Threads) == q.Limit {
			page.NextCursor = strconv.Itoa(page.Threads[len(page.Threads)-1].Number)
			break
		}
		page.Threads = append(page.Threads, t)
	}
	return page, nil
}

func (f *pagedReviews) Standing(context.Context, review.Actor, string) (review.Standing, error) {
	return f.standing, nil
}

type threadsPage struct {
	Threads []struct {
		Number     int  `json:"number"`
		Version    int  `json:"version"`
		MayResolve bool `json:"may_resolve"`
		Comments   []struct {
			Body      string `json:"body"`
			MayEdit   bool   `json:"may_edit"`
			MayDelete bool   `json:"may_delete"`
		} `json:"comments"`
	} `json:"threads"`
	Next string `json:"next"`
}

func getThreads(t *testing.T, h http.Handler, host, cursor string) threadsPage {
	t.Helper()
	target := reviewThreadsRoute
	if cursor != "" {
		target += "?cursor=" + cursor
	}
	rec := do(t, h, http.MethodGet, host, target, nil)
	var page threadsPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s on %s = %d %v", target, host, rec.Code, err)
	}
	return page
}

// A page of threads ends once their comments reach a byte budget, with whole
// threads and the next cursor; comments are read a few threads at a time.
func TestReviewThreadsPageByBytes(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	const threads, comments, body = 30, 4, 32 << 10
	reviews := &pagedReviews{standing: review.Standing{PublishedVersion: 1, LatestVersion: 1}}
	for n := 1; n <= threads; n++ {
		th := review.Thread{Slug: "plans", Number: n, Version: 1, Path: "index.html", Anchor: review.Anchor{Kind: review.AnchorPage}}
		for range comments {
			th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Body: strings.Repeat("<&>", body/3)})
		}
		reviews.threads = append(reviews.threads, th)
	}
	h := fx.handler(Options{Gate: &fakeGate{allow: true}, Reviews: reviews})

	var got []int
	pages, cursor := 0, ""
	for {
		page := getThreads(t, h, "plans.art.test", cursor)
		pages++
		size := 0
		for _, th := range page.Threads {
			got = append(got, th.Number)
			for _, c := range th.Comments {
				size += len(c.Body)
			}
		}
		if limit := reviewPageBytes + comments*body; size > limit {
			t.Errorf("GET threads?cursor=%s = %d bytes of comments, want at most %d", cursor, size, limit)
		}
		if page.Next == "" || pages > threads {
			break
		}
		cursor = page.Next
	}
	want := make([]int, threads)
	for i := range want {
		want[i] = i + 1
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("the threads over every page (-want +got):\n%s", diff)
	}
	if pages < 2 {
		t.Errorf("%d threads of %d bytes each came in %d page, want several", threads, comments*body, pages)
	}
	for _, limit := range reviews.limits {
		if limit > reviewChunk {
			t.Errorf("List was asked for %d threads at once, want at most %d", limit, reviewChunk)
		}
	}
}

// A version that is neither published, the latest nor staged is only read: no
// writes, no moderator, and only the threads written up to it.
func TestReviewOldVersionIsReadOnly(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	fx.add(t, "plans", 41, 2, nil, []testFile{{"index.html", "text/html", "<body>v2</body>"}})
	fx.add(t, "plans", 42, 3, nil, []testFile{{"index.html", "text/html", "<body>v3</body>"}})
	fx.res.versions["plans"][3].Staged = true
	fx.res.latest["plans"] = fx.res.versions["plans"][2]
	for _, n := range []int{1, 2, 3} {
		fx.res.versions["plans"][n].Review = true
	}
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	mine := review.Comment{Kind: review.KindComment, Body: "x", CreatedAt: now, Author: review.Author{Kind: review.AuthorMember, Handle: "alice"}}
	reviews := &pagedReviews{standing: review.Standing{Moderator: true, PublishedVersion: 2, LatestVersion: 3}}
	for n, v := range []int{1, 2, 1, 3} {
		reviews.threads = append(reviews.threads, review.Thread{Slug: "plans", Number: n + 1, Version: v, Path: "index.html",
			Anchor: review.Anchor{Kind: review.AnchorPage}, Comments: []review.Comment{mine}})
	}
	h := fx.handler(Options{Gate: &fakeGate{allow: true}, Reviews: reviews, Now: func() time.Time { return now },
		ReviewWrites: ratelimit.New(ReviewWritesPerMinute, ratelimit.Options{Now: func() time.Time { return now }, Scope: ratelimit.ScopeIP})})
	const thread = `{"file":"index.html","anchor":{"kind":"page"},"body":"x"}`

	for _, tt := range []struct {
		name, host string
		readOnly   bool
		threads    []int
	}{
		{"an old version", "plans--v1.art.test", true, []int{1, 3}},
		{"the published version", "plans.art.test", false, []int{1, 2, 3, 4}},
		{"the published version by its number", "plans--v2.art.test", false, []int{1, 2, 3, 4}},
		{"a staged version", "plans--v3.art.test", false, []int{1, 2, 3, 4}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reviews.opened = nil
			me := do(t, h, http.MethodGet, tt.host, reviewMeRoute, nil)
			wantMe := []string{`"read_only":` + strconv.FormatBool(tt.readOnly), `"moderator":` + strconv.FormatBool(!tt.readOnly)}
			for _, want := range wantMe {
				if !strings.Contains(me.Body.String(), want) {
					t.Errorf("GET me on %s = %s, want %s", tt.host, me.Body.String(), want)
				}
			}

			page := getThreads(t, h, tt.host, "")
			var got []int
			for _, th := range page.Threads {
				got = append(got, th.Number)
				if th.MayResolve == tt.readOnly || th.Comments[0].MayEdit == tt.readOnly || th.Comments[0].MayDelete == tt.readOnly {
					t.Errorf("thread %d on %s: may resolve %t, edit %t, delete %t; want %t", th.Number, tt.host,
						th.MayResolve, th.Comments[0].MayEdit, th.Comments[0].MayDelete, !tt.readOnly)
				}
			}
			if diff := cmp.Diff(tt.threads, got); diff != "" {
				t.Errorf("GET threads on %s (-want +got):\n%s", tt.host, diff)
			}

			if !tt.readOnly {
				if rec := post(t, h, tt.host, reviewThreadsRoute, thread, nil); rec.Code != http.StatusCreated || len(reviews.opened) != 1 {
					t.Errorf("POST threads on %s = %d %s, want 201", tt.host, rec.Code, rec.Body.String())
				}
				return
			}
			// Every write is refused ahead of the comments, which here take only
			// new threads.
			for _, w := range []struct{ method, target, body string }{
				{http.MethodPost, reviewThreadsRoute, thread},
				{http.MethodPost, ReviewPrefix + "threads/1/comments", `{"body":"x"}`},
				{http.MethodPost, ReviewPrefix + "threads/1/resolve", `{}`},
				{http.MethodPost, ReviewPrefix + "threads/1/reopen", `{}`},
				{http.MethodPatch, ReviewPrefix + "comments/1", `{"body":"y"}`},
				{http.MethodDelete, ReviewPrefix + "comments/1", ``},
				{http.MethodPost, reviewGuestRoute, `{"name":"x"}`},
			} {
				req := httptest.NewRequest(w.method, w.target, strings.NewReader(w.body))
				req.Host, req.RemoteAddr = tt.host, "203.0.113.9:4000"
				req.Header.Set("Origin", "https://"+tt.host)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"code":"forbidden"`) {
					t.Errorf("%s %s on %s = %d %s, want 403", w.method, w.target, tt.host, rec.Code, rec.Body.String())
				}
			}
			if len(reviews.opened) != 0 {
				t.Errorf("writes on %s reached the comments: %+v", tt.host, reviews.opened)
			}
		})
	}
}

func TestReviewSignIn(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g, Reviews: &recordedReviews{}})
	const host = "plans.art.test"

	rec := do(t, h, http.MethodGet, host, reviewSignInRoute+"?path=%2Fabout%23kazari-thread-2", browser)
	if diff := cmp.Diff([]string{"plans /about#kazari-thread-2"}, g.signIns); rec.Code != http.StatusFound || diff != "" {
		t.Errorf("GET the sign-in of a public page = %d, sign-ins (-want +got):\n%s", rec.Code, diff)
	}
	if rec := post(t, h, host, reviewSignInRoute, "{}", nil); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
		t.Errorf("POST the sign-in = %d with Allow %q, want 405 and GET", rec.Code, rec.Header().Get("Allow"))
	}
	g.signIns = nil
	fx.res.latest["plans"].Visibility = artifact.Members
	if rec := do(t, h, http.MethodGet, host, reviewSignInRoute, browser); rec.Code != http.StatusNotFound || len(g.signIns) != 0 {
		t.Errorf("GET the sign-in of a members page = %d with %d sign-ins started, want 404 and none", rec.Code, len(g.signIns))
	}
}

func TestReviewKeySignInWithoutReview(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	reviews := &recordedReviews{}
	g := &fakeGate{viewer: gate.Access{Via: gate.ViaMember, Handle: "ana", NoReview: true}}
	h := fx.handler(Options{Gate: g, Reviews: reviews})
	const host = "plans.art.test"
	writes := []struct{ method, target, body string }{
		{http.MethodPost, reviewThreadsRoute, `{"file":"index.html","anchor":{"kind":"page"},"body":"x"}`},
		{http.MethodPost, reviewGuestRoute, `{"name":"Ana"}`},
		{http.MethodPost, ReviewPrefix + "threads/1/comments", `{"body":"x"}`},
		{http.MethodPost, ReviewPrefix + "threads/1/resolve", `{}`},
		{http.MethodPost, ReviewPrefix + "threads/1/reopen", `{}`},
		{http.MethodPatch, ReviewPrefix + "comments/1", `{"body":"x"}`},
		{http.MethodDelete, ReviewPrefix + "comments/1", ``},
	}
	for _, visibility := range []artifact.Visibility{artifact.Public, artifact.Members} {
		fx.res.latest["plans"].Visibility = visibility
		for _, target := range []string{reviewMeRoute, reviewThreadsRoute} {
			if rec := do(t, h, http.MethodGet, host, target, nil); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), `"ana"`) {
				t.Errorf("GET %s on a %s page = %d %s, want 403 without the member", target, visibility, rec.Code, rec.Body.String())
			}
		}
		for _, w := range writes {
			req := httptest.NewRequest(w.method, w.target, strings.NewReader(w.body))
			req.Host = host
			req.RemoteAddr = "203.0.113.9:4000"
			req.Header.Set("Origin", "https://"+host)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s on a %s page = %d %s, want 403", w.method, w.target, visibility, rec.Code, rec.Body.String())
			}
		}
	}
	if len(reviews.actors) != 0 || len(reviews.seen) != 0 {
		t.Errorf("the comments were reached %d times and marked seen for %v, want neither", len(reviews.actors), reviews.seen)
	}
}

var layerColour = regexp.MustCompile(`#([0-9a-fA-F]{2})([0-9a-fA-F]{2})([0-9a-fA-F]{2})\b|rgba?\((\d+),? (\d+),? (\d+)`)

// The layer sits on someone else's page, so it brings no hue of its own: every colour it names is a grey, but for
// the one that marks a failure, and the highlight the script draws on the page is the stylesheet's mark.
func TestReviewLayerIsNeutral(t *testing.T) {
	const maxSpread = 16
	for _, name := range []string{"review/review.css", "review/review.js"} {
		body, err := reviewFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			if strings.Contains(line, "--danger:") {
				continue
			}
			for _, m := range layerColour.FindAllStringSubmatch(line, -1) {
				lo, hi := 255, 0
				for _, c := range m[1:] {
					if c == "" {
						continue
					}
					v, err := strconv.ParseUint(c, 16, 8)
					if m[1] == "" {
						v, err = strconv.ParseUint(c, 10, 8)
					}
					if err != nil {
						t.Fatalf("%s:%d: reading %q: %v", name, i+1, m[0], err)
					}
					lo, hi = min(lo, int(v)), max(hi, int(v))
				}
				if hi-lo > maxSpread {
					t.Errorf("%s:%d: %s has a hue (channels %d apart), want a grey within %d", name, i+1, m[0], hi-lo, maxSpread)
				}
			}
		}
	}

	css, _ := reviewFS.ReadFile("review/review.css")
	js, _ := reviewFS.ReadFile("review/review.js")
	mark := regexp.MustCompile(`--mark: #([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2});`).FindSubmatch(css)
	if mark == nil {
		t.Fatal("review.css declares no --mark")
	}
	var rgb []string
	for _, c := range mark[1:] {
		v, _ := strconv.ParseUint(string(c), 16, 8)
		rgb = append(rgb, strconv.FormatUint(v, 10))
	}
	want := "rgba(" + strings.Join(rgb, ", ") + ", "
	if n := strings.Count(string(js), want); n != 2 {
		t.Errorf("review.js has %s %d times, want it in both highlights as review.css's --mark %s", want, n, mark[0])
	}
}
