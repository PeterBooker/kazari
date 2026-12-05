package site

import (
	"net/http"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/headers"
	"github.com/PeterBooker/kazari/internal/redirects"
)

const testRules = `/old            /docs/page.html
/temp           /index.html         302
/blog/*         /docs/:splat        302
/out            https://example.com/a#top
/app/*          /shell.html         200
/section/*      /docs/              200
/part/*         /docs               200
/short/*        /shell              200
/gone/*         /missing.html       200
/index.html     /never              302
/docs           /never              302
/wiki/*         /md/                200
/memo/*         /md                 200
/md             /never              302
/rules          /_redirects         200
/own            /_headers           200
/far/*          /unknown-:splat
`

func rulesFixture(t *testing.T, meta map[string]string) *fixture {
	t.Helper()
	fx := newFixture(t)
	fx.add(t, "rules", 30, 1, meta, []testFile{
		{"index.html", "text/html", "rules index"},
		{"shell.html", "text/html", "app shell"},
		{"docs/index.html", "text/html", "docs index"},
		{"docs/page.html", "text/html", "docs page"},
		{"md/index.md", "text/markdown", "md index"},
		{redirects.File, "text/plain", testRules},
		{headers.File, "text/plain", "/docs/*\n  Link: </a>; rel=next\n"},
	})
	return fx
}

func TestRedirectRules(t *testing.T) {
	fx := rulesFixture(t, nil)
	h := fx.handler(Options{DefaultCSP: testCSP})
	tests := []struct {
		name     string
		host     string
		target   string
		status   int
		location string
		body     string
		cache    string
	}{
		{"permanent by default", "rules.art.test", "/old", 301, "/docs/page.html", "", cacheLatest},
		{"temporary", "rules.art.test", "/temp", 302, "/index.html", "", cacheLatest},
		{"trailing slash", "rules.art.test", "/old/", 301, "/docs/page.html", "", cacheLatest},
		{"splat", "rules.art.test", "/blog/2026/a%20b", 302, "/docs/2026/a%20b", "", cacheLatest},
		{"query carried over", "rules.art.test", "/temp?a=1&b=2", 302, "/index.html?a=1&b=2", "", cacheLatest},
		{"query ahead of the fragment", "rules.art.test", "/out?a=1", 301, "https://example.com/a?a=1#top", "", cacheLatest},
		{"version host", "rules--v1.art.test", "/old", 301, "/docs/page.html", "", "public, max-age=31536000, immutable"},
		{"rewrite", "rules.art.test", "/app/settings/keys", 200, "", "app shell", cacheLatest},
		{"rewrite to a directory", "rules.art.test", "/section/x", 200, "", "docs index", cacheLatest},
		{"rewrite to a directory without its slash", "rules.art.test", "/part/x", 200, "", "docs index", cacheLatest},
		{"rewrite to a directory with index.md", "rules.art.test", "/wiki/x", 200, "", "md index", cacheLatest},
		{"rewrite to such a directory without its slash", "rules.art.test", "/memo/x", 200, "", "md index", cacheLatest},
		{"rewrite to a page without its extension", "rules.art.test", "/short/x", 200, "", "app shell", cacheLatest},
		{"rewrite to a missing file", "rules.art.test", "/gone/x", 404, "", "", ""},
		{"a file wins", "rules.art.test", "/index.html", 200, "", "rules index", cacheLatest},
		{"a directory wins", "rules.art.test", "/docs", 301, "/docs/", "", cacheLatest},
		{"a directory with index.md wins", "rules.art.test", "/md", 301, "/md/", "", cacheLatest},
		{"the rules are not a page", "rules.art.test", "/_redirects", 404, "", "", ""},
		{"nor through a rewrite", "rules.art.test", "/rules", 404, "", "", ""},
		{"nor are the headers", "rules.art.test", "/own", 404, "", "", ""},
		{"a redirect to a missing page", "rules.art.test", "/far/away", 301, "/unknown-away", "", cacheLatest},
		{"no rule", "rules.art.test", "/nothing", 404, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rec := do(t, h, method, tt.host, tt.target, nil)
				if rec.Code != tt.status {
					t.Fatalf("%s %s = %d, want %d", method, tt.target, rec.Code, tt.status)
				}
				if got := rec.Header().Get("Location"); got != tt.location {
					t.Errorf("%s %s Location = %q, want %q", method, tt.target, got, tt.location)
				}
				if method == http.MethodGet && tt.body != "" && rec.Body.String() != tt.body {
					t.Errorf("GET %s body = %q, want %q", tt.target, rec.Body.String(), tt.body)
				}
				if tt.cache != "" {
					checkHeaders(t, rec, map[string]string{
						"Cache-Control":           tt.cache,
						"Content-Security-Policy": testCSP,
						"X-Content-Type-Options":  "nosniff",
					})
				}
			}
		})
	}
	checkClosed(t, fx)
}

func TestRedirectRulesAheadOfSPA(t *testing.T) {
	fx := rulesFixture(t, map[string]string{artifact.MetaSPA: "true"})
	h := fx.handler(Options{})
	if rec := do(t, h, http.MethodGet, "rules.art.test", "/old", nil); rec.Code != 301 {
		t.Errorf("GET /old on a single-page app = %d, want the rule's 301", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "rules.art.test", "/route", nil); rec.Code != 200 || rec.Body.String() != "rules index" {
		t.Errorf("GET /route = %d %q, want index.html", rec.Code, rec.Body.String())
	}
}

func TestRedirectRulesBehindTheGate(t *testing.T) {
	fx := rulesFixture(t, nil)
	fx.res.latest["rules"].Visibility = artifact.Members
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g})
	rec := do(t, h, http.MethodGet, "rules.art.test", "/out", nil)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("Location") != "" {
		t.Errorf("GET /out without access = %d with Location %q, want the gate's 401 and no redirect", rec.Code, rec.Header().Get("Location"))
	}
	g.allow = true
	rec = do(t, h, http.MethodGet, "rules.art.test", "/out", nil)
	if rec.Code != 301 {
		t.Fatalf("GET /out with access = %d, want 301", rec.Code)
	}
	checkHeaders(t, rec, map[string]string{"Cache-Control": cacheGated, "Location": "https://example.com/a#top"})
}

func TestRedirectRulesThenNotFoundPage(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "rules", 30, 1, nil, []testFile{
		{"404.html", "text/html", "own not found"},
		{redirects.File, "text/plain", "/gone/* /missing.html 200\n"},
	})
	h := fx.handler(Options{})
	for _, target := range []string{"/gone/x", "/nothing"} {
		rec := do(t, h, http.MethodGet, "rules.art.test", target, nil)
		if rec.Code != 404 || rec.Body.String() != "own not found" {
			t.Errorf("GET %s = %d %q, want the artifact's 404.html", target, rec.Code, rec.Body.String())
		}
	}
}

func TestRedirectRulesNotForAWorkerScript(t *testing.T) {
	fx := rulesFixture(t, nil)
	h := fx.handler(Options{})
	rec := do(t, h, http.MethodGet, "rules.art.test", "/app/sw.js", http.Header{"Service-Worker": {"script"}})
	if rec.Code != 200 || rec.Body.String() != evictionScript {
		t.Errorf("a worker script at a rewritten path = %d %q, want the eviction script", rec.Code, rec.Body.String())
	}
}

func TestRedirectRulesParsedOnce(t *testing.T) {
	fx := rulesFixture(t, nil)
	h := fx.handler(Options{})
	for range 3 {
		if rec := do(t, h, http.MethodGet, "rules.art.test", "/old", nil); rec.Code != 301 {
			t.Fatalf("GET /old = %d, want 301", rec.Code)
		}
	}
	if fx.blobs.opens != 1 {
		t.Errorf("the rules were opened %d times for 3 requests, want 1", fx.blobs.opens)
	}
}

func TestRedirectRulesTooLarge(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "rules", 30, 1, nil, []testFile{
		{"index.html", "text/html", "rules index"},
		{redirects.File, "text/plain", "/old /index.html\n" + strings.Repeat("#", redirects.MaxBytes)},
	})
	h := fx.handler(Options{})
	if rec := do(t, h, http.MethodGet, "rules.art.test", "/old", nil); rec.Code != 404 {
		t.Errorf("GET /old with rules over %d bytes = %d, want 404", redirects.MaxBytes, rec.Code)
	}
	if fx.blobs.opens != 0 {
		t.Errorf("rules over the limit were opened %d times, want 0", fx.blobs.opens)
	}
}
