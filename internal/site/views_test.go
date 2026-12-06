package site

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/views"
)

type fakeViews struct {
	mu   sync.Mutex
	hits []views.Hit
}

func (v *fakeViews) Record(_ *http.Request, h views.Hit) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.hits = append(v.hits, h)
}

func (v *fakeViews) take() []views.Hit {
	v.mu.Lock()
	defer v.mu.Unlock()
	h := v.hits
	v.hits = nil
	return h
}

// The handler offers every HTML file it serves; the recorder decides which
// offers are views.
func TestViewsOffered(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	v := &fakeViews{}
	h := fx.handler(Options{Views: v, Gate: &fakeGate{allow: true}})
	const referer = "https://example.org/post"
	header := http.Header{"User-Agent": {"Firefox"}, "X-Forwarded-For": {"198.51.100.7"}, "Referer": {referer}}
	public := gate.Access{Via: gate.ViaPublic}
	demo, spa, team := int64(len("demo")), int64(len("spa")), int64(len("team"))

	tests := []struct {
		name, host, path string
		want             []views.Hit
	}{
		{"index", "demo.art.test", "/", []views.Hit{{ArtifactID: demo, Path: "index.html", Version: 2, Access: public, Referrer: referer}}},
		{"page", "demo.art.test", "/docs/page.html", []views.Hit{{ArtifactID: demo, Path: "docs/page.html", Version: 2, Access: public, Referrer: referer}}},
		{"pinned version", "demo--v1.art.test", "/", []views.Hit{{ArtifactID: demo, Path: "index.html", Version: 1, Access: public, Referrer: referer}}},
		{"spa route", "spa.art.test", "/reports/q3", []views.Hit{{ArtifactID: spa, Path: "index.html", Version: 1, Access: public, Referrer: referer}}},
		{"members page", "team.art.test", "/", []views.Hit{{ArtifactID: team, Path: "index.html", Version: 2, Access: gate.Access{Via: gate.ViaMember, Handle: "alice"}, Referrer: referer}}},
		{"script", "demo.art.test", "/app.js", nil},
		{"directory redirect", "demo.art.test", "/docs", nil},
		{"own 404 page", "custom.art.test", "/missing", nil},
		{"missing artifact", "nope.art.test", "/", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			do(t, h, http.MethodGet, tt.host, tt.path, header)
			got := v.take()
			for i := range got {
				if got[i].UA != "Firefox" || got[i].IP == "" {
					t.Errorf("GET %s%s: hit %d has UA %q and IP %q, want the request's", tt.host, tt.path, i, got[i].UA, got[i].IP)
				}
				got[i].UA, got[i].IP = "", ""
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("GET %s%s offered (-want +got):\n%s", tt.host, tt.path, diff)
			}
		})
	}
}

func TestHTML(t *testing.T) {
	for ct, want := range map[string]bool{
		"text/html":                 true,
		"text/html; charset=utf-8":  true,
		"TEXT/HTML ; charset=utf-8": true,
		"text/plain":                false,
		"application/xhtml+xml":     false,
		"":                          false,
	} {
		if got := html(ct); got != want {
			t.Errorf("html(%q) = %v, want %v", ct, got, want)
		}
	}
}

// A page under review is a view, and so is its revalidation; a Markdown page's
// too, reviewed or not.
func TestViewsOfferedRevalidations(t *testing.T) {
	fx := newFixture(t)
	fx.addReviewed(t)
	fx.add(t, "notes", 41, 1, nil, []testFile{{"readme.md", "text/markdown; charset=utf-8", "# Read me\n"}})
	tests := []struct {
		name, host, path string
		reviews          Reviews
	}{
		{"html under review", "plans.art.test", "/", noReviews{}},
		{"markdown under review", "plans.art.test", "/notes.md", noReviews{}},
		{"markdown", "notes.art.test", "/readme.md", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := &fakeViews{}
			h := fx.handler(Options{Views: v, Gate: &fakeGate{allow: true}, Reviews: tt.reviews})
			first := do(t, h, http.MethodGet, tt.host, tt.path, browser)
			if first.Code != http.StatusOK {
				t.Fatalf("GET %s%s = %d, want 200", tt.host, tt.path, first.Code)
			}
			again := do(t, h, http.MethodGet, tt.host, tt.path, http.Header{"Accept": browser["Accept"], "If-None-Match": {first.Header().Get("ETag")}})
			if again.Code != http.StatusNotModified {
				t.Fatalf("GET %s%s with its ETag = %d, want 304", tt.host, tt.path, again.Code)
			}
			if got := len(v.take()); got != 2 {
				t.Errorf("GET %s%s, then its revalidation, offered %d views, want 2", tt.host, tt.path, got)
			}
		})
	}
}

// The share link a page was opened through reaches the recorder, which counts by it.
func TestViewsOfferedThroughShareLink(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	v := &fakeViews{}
	link := gate.Access{Via: gate.ViaShareLink, Link: "ab2cd3ef", LinkLabel: "Acme"}
	h := fx.handler(Options{Views: v, Gate: &fakeGate{allow: true, viewer: link}})
	do(t, h, http.MethodGet, "team--v1.art.test", "/", http.Header{"User-Agent": {"Firefox"}})
	got := v.take()
	if len(got) != 1 || got[0].Access != link || got[0].Version != 1 {
		t.Errorf("GET team--v1 through a share link offered %+v, want one hit of version 1 with the link", got)
	}
}

// With analytics on, a version's page is asked for on every load, so each counts;
// its other files stay kept for good.
func TestViewsPinnedPagesRevalidate(t *testing.T) {
	fx := newFixture(t)
	v := &fakeViews{}
	h := fx.handler(Options{Views: v})
	page := do(t, h, http.MethodGet, "demo--v2.art.test", "/", browser)
	if cc := page.Header().Get("Cache-Control"); cc != cacheLatest {
		t.Errorf("Cache-Control of a version's page with analytics on = %q, want %q", cc, cacheLatest)
	}
	again := do(t, h, http.MethodGet, "demo--v2.art.test", "/", http.Header{"Accept": browser["Accept"], "If-None-Match": {page.Header().Get("ETag")}})
	if again.Code != http.StatusNotModified {
		t.Errorf("a revalidation of a version's page = %d, want 304", again.Code)
	}
	if got := len(v.take()); got != 2 {
		t.Errorf("a version's page, then its revalidation, offered %d views, want 2", got)
	}
	if cc := do(t, h, http.MethodGet, "demo--v2.art.test", "/app.js", nil).Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control of a version's script with analytics on = %q, want it kept for good", cc)
	}
	if cc := do(t, fx.handler(Options{}), http.MethodGet, "demo--v2.art.test", "/", browser).Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control of a version's page with analytics and review off = %q, want it kept for good", cc)
	}
}

// Where every load of a page must reach the handler, the version's own Cache-Control
// keeps what forbids a cache but loses what lets one keep the page; its other files keep theirs.
func TestOwnCacheOnPages(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "cached", 50, 1, nil, []testFile{
		{"index.html", "text/html", "<body>cached</body>"},
		{"secret.html", "text/html", "<body>secret</body>"},
		{"app.js", "application/javascript", "1"},
		{"_headers", "text/plain", "/*\n  Cache-Control: public, max-age=600, stale-while-revalidate=60\n/secret.html\n  Cache-Control: no-store\n"},
	})
	for _, tt := range []struct {
		name string
		opts Options
		page string
	}{
		{"analytics on", Options{Views: &fakeViews{}}, "public, no-cache"},
		{"review on", Options{Gate: &fakeGate{allow: true}, Reviews: noReviews{}}, "public, no-cache"},
		{"both off", Options{}, "public, max-age=600, stale-while-revalidate=60"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := fx.handler(tt.opts)
			for _, c := range []struct{ path, want string }{
				{"/", tt.page},
				{"/app.js", "public, max-age=600, stale-while-revalidate=60"},
			} {
				if got := do(t, h, http.MethodGet, "cached.art.test", c.path, browser).Header().Get("Cache-Control"); got != c.want {
					t.Errorf("Cache-Control of %s = %q, want %q", c.path, got, c.want)
				}
			}
			if got := do(t, h, http.MethodGet, "cached.art.test", "/secret.html", browser).Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
				t.Errorf("Cache-Control of a page the owner marks no-store = %q, want no-store kept", got)
			}
		})
	}
}
