package site

import (
	"net/http"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
)

func cleanFixture(t *testing.T, meta map[string]string) *fixture {
	t.Helper()
	fx := newFixture(t)
	fx.add(t, "pages", 30, 1, meta, []testFile{
		{"index.html", "text/html", "front"},
		{"404.html", "text/html", "root not found"},
		{"about.html", "text/html", "about"},
		{"team.html", "text/html", "team page"},
		{"team/index.html", "text/html", "team index"},
		{"v1.2.html", "text/html", "release"},
		{"data.json", "application/json", "{}"},
		{"docs/guide.html", "text/html", "guide"},
		{"docs/404.html", "text/html", "docs not found"},
		{"x.html.html", "text/html", "named twice"},
		{"notes/index.md", "text/markdown", "notes index"},
		{"both/index.html", "text/html", "both index"},
		{"both/index.md", "text/markdown", "both markdown"},
		{"drafts/index.markdown", "text/markdown", "drafts index"},
		{"guide.md", "text/markdown", "guide in markdown"},
		{"a/b/c/d/e/f/g/h/404.html", "text/html", "eight deep"},
		{"a/b/c/d/e/f/g/h/i/404.html", "text/html", "too deep"},
	})
	return fx
}

func TestCleanURLs(t *testing.T) {
	fx := cleanFixture(t, nil)
	h := fx.handler(Options{DefaultCSP: testCSP})
	tests := []struct {
		name     string
		target   string
		status   int
		location string
		body     string
	}{
		{"page without its extension", "/about", 200, "", "about"},
		{"page with its extension", "/about.html", 200, "", "about"},
		{"page in a directory", "/docs/guide", 200, "", "guide"},
		{"name with a dot", "/v1.2", 200, "", "release"},
		{"page asked for as a directory", "/about/?a=1", 301, "/about?a=1", ""},
		{"a directory wins over a page", "/team", 301, "/team/", ""},
		{"the directory itself", "/team/", 200, "", "team index"},
		{"index.md answers a directory without index.html", "/notes/", 200, "", "notes index"},
		{"a directory with index.md", "/notes", 301, "/notes/", ""},
		{"index.html wins over index.md", "/both/", 200, "", "both index"},
		{"index.markdown is no index", "/drafts/", 404, "", "root not found"},
		{"only pages lose their extension", "/data", 404, "", "root not found"},
		{"Markdown keeps its extension", "/guide", 404, "", "root not found"},
		{"a page's own address gets no second extension", "/x.html", 404, "", "root not found"},
		{"the not-found page is no page of its own", "/404", 404, "", "root not found"},
		{"nor in a directory", "/docs/404", 404, "", "docs not found"},
		{"miss at the root", "/missing", 404, "", "root not found"},
		{"miss below a directory with its own page", "/docs/missing", 404, "", "docs not found"},
		{"miss deeper down", "/docs/x/y/z.png", 404, "", "docs not found"},
		{"miss on a directory", "/docs/", 404, "", "docs not found"},
		{"miss in another directory", "/other/missing", 404, "", "root not found"},
		{"miss at the depth looked at", "/a/b/c/d/e/f/g/h/missing", 404, "", "eight deep"},
		{"miss past the depth looked at", "/a/b/c/d/e/f/g/h/i/missing", 404, "", "eight deep"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rec := do(t, h, method, "pages.art.test", tt.target, nil)
				if rec.Code != tt.status {
					t.Errorf("%s %s = %d, want %d", method, tt.target, rec.Code, tt.status)
					continue
				}
				if got := rec.Header().Get("Location"); got != tt.location {
					t.Errorf("%s %s Location = %q, want %q", method, tt.target, got, tt.location)
				}
				if method == http.MethodGet && rec.Body.String() != tt.body {
					t.Errorf("GET %s body = %q, want %q", tt.target, rec.Body.String(), tt.body)
				}
				checkHeaders(t, rec, map[string]string{"Content-Security-Policy": testCSP, "X-Content-Type-Options": "nosniff"})
			}
		})
	}
	checkClosed(t, fx)
}

func TestCleanURLsOnAVersionHost(t *testing.T) {
	fx := cleanFixture(t, nil)
	h := fx.handler(Options{})
	rec := do(t, h, http.MethodGet, "pages--v1.art.test", "/about", nil)
	if rec.Code != 200 || rec.Body.String() != "about" {
		t.Fatalf("GET /about on the version host = %d %q, want the page", rec.Code, rec.Body.String())
	}
	checkHeaders(t, rec, map[string]string{
		"Cache-Control": "public, max-age=31536000, immutable",
		"Content-Type":  "text/html; charset=utf-8",
		"ETag":          `"` + fx.hash("pages", 1, "about.html") + `"`,
	})
}

func TestCleanURLsAheadOfSPA(t *testing.T) {
	fx := cleanFixture(t, map[string]string{artifact.MetaSPA: "true"})
	h := fx.handler(Options{})
	for target, want := range map[string]string{"/about": "about", "/route": "front", "/docs/route": "front"} {
		if rec := do(t, h, http.MethodGet, "pages.art.test", target, nil); rec.Code != 200 || rec.Body.String() != want {
			t.Errorf("GET %s on a single-page app = %d %q, want %q", target, rec.Code, rec.Body.String(), want)
		}
	}
	if rec := do(t, h, http.MethodGet, "pages.art.test", "/docs/missing.png", nil); rec.Code != 404 || rec.Body.String() != "docs not found" {
		t.Errorf("GET /docs/missing.png = %d %q, want the nearest 404.html", rec.Code, rec.Body.String())
	}
}

func TestCleanURLsNotForAWorkerScript(t *testing.T) {
	fx := cleanFixture(t, nil)
	h := fx.handler(Options{})
	rec := do(t, h, http.MethodGet, "pages.art.test", "/about", http.Header{"Service-Worker": {"script"}})
	if rec.Code != 200 || rec.Body.String() != evictionScript {
		t.Errorf("a worker script at a page's clean address = %d %q, want the eviction script", rec.Code, rec.Body.String())
	}
}
