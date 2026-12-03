package site

import (
	"net/http"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
)

func testURL(label string) string { return "https://" + label + "." + testBase + "/" }

func TestCanonicalLink(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "pages", 30, 1, map[string]string{artifact.MetaSPA: "true"}, []testFile{
		{"index.html", "text/html", "front"},
		{"docs/index.html", "text/html", "docs"},
		{"a b/<c>.html", "text/html", "odd"},
		{"report.pdf", "application/pdf", "%PDF"},
	})
	h := fx.handler(Options{URL: testURL})
	tests := []struct {
		name   string
		host   string
		target string
		status int
		want   string
	}{
		{"root", "pages--v1.art.test", "/", 200, `<https://pages.art.test/>; rel="canonical"`},
		{"index by name", "pages--v1.art.test", "/index.html", 200, `<https://pages.art.test/index.html>; rel="canonical"`},
		{"directory", "pages--v1.art.test", "/docs/", 200, `<https://pages.art.test/docs/>; rel="canonical"`},
		{"query left out", "pages--v1.art.test", "/docs/?page=2", 200, `<https://pages.art.test/docs/>; rel="canonical"`},
		{"file that is no page", "pages--v1.art.test", "/report.pdf", 200, `<https://pages.art.test/report.pdf>; rel="canonical"`},
		{"path that needs escaping", "pages--v1.art.test", "/a%20b/%3Cc%3E.html", 200, `<https://pages.art.test/a%20b/%3Cc%3E.html>; rel="canonical"`},
		{"path that is cleaned", "pages--v1.art.test", "//docs//", 200, `<https://pages.art.test/docs/>; rel="canonical"`},
		{"route of a single-page app", "pages--v1.art.test", "/settings/keys", 200, `<https://pages.art.test/settings/keys>; rel="canonical"`},
		{"published host", "pages.art.test", "/", 200, ""},
		{"redirect to a directory", "pages--v1.art.test", "/docs", 301, ""},
		{"miss", "pages--v1.art.test", "/missing.png", 404, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rec := do(t, h, method, tt.host, tt.target, nil)
				if rec.Code != tt.status {
					t.Errorf("%s %s = %d, want %d", method, tt.target, rec.Code, tt.status)
					continue
				}
				if got := rec.Header().Get("Link"); got != tt.want {
					t.Errorf("%s %s Link = %q, want %q", method, tt.target, got, tt.want)
				}
			}
		})
	}

	etag := `"` + fx.hash("pages", 1, "index.html") + `"`
	rec := do(t, h, http.MethodGet, "pages--v1.art.test", "/", http.Header{"If-None-Match": {etag}})
	if rec.Code != http.StatusNotModified || rec.Header().Get("Link") != `<https://pages.art.test/>; rel="canonical"` {
		t.Errorf("revalidation = %d with Link %q, want 304 and the canonical link", rec.Code, rec.Header().Get("Link"))
	}
}

func TestCanonicalLinkNeedsAnAddress(t *testing.T) {
	fx := newFixture(t)
	rec := do(t, fx.handler(Options{}), http.MethodGet, "demo--v1.art.test", "/", nil)
	if rec.Code != 200 || rec.Header().Get("Link") != "" {
		t.Errorf("GET / without Options.URL = %d with Link %q, want 200 and none", rec.Code, rec.Header().Get("Link"))
	}
}

func TestCanonicalLinkOnGatedVersions(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	fx.add(t, "draft", 40, 1, nil, []testFile{{"index.html", "text/html", "live"}})
	fx.add(t, "draft", 41, 2, nil, []testFile{{"index.html", "text/html", "staged"}})
	fx.res.latest["draft"] = fx.res.versions["draft"][1]
	fx.res.versions["draft"][2].Staged = true
	g := &fakeGate{}
	h := fx.handler(Options{URL: testURL, Gate: g})

	rec := do(t, h, http.MethodGet, "team--v1.art.test", "/", nil)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("Link") != "" {
		t.Errorf("a members page's version without access = %d with Link %q, want the gate's 401 and no link", rec.Code, rec.Header().Get("Link"))
	}
	g.allow = true

	rec = do(t, h, http.MethodGet, "team--v1.art.test", "/", nil)
	if rec.Code != 200 || rec.Header().Get("Link") != `<https://team.art.test/>; rel="canonical"` {
		t.Errorf("a members page's version = %d with Link %q, want its published address", rec.Code, rec.Header().Get("Link"))
	}
	rec = do(t, h, http.MethodGet, "draft--v2.art.test", "/", nil)
	if rec.Code != 200 || rec.Body.String() != "staged" || rec.Header().Get("Link") != "" {
		t.Errorf("a staged version = %d %q with Link %q, want the page and no link", rec.Code, rec.Body.String(), rec.Header().Get("Link"))
	}
	rec = do(t, h, http.MethodGet, "draft--v1.art.test", "/", nil)
	if rec.Header().Get("Link") != `<https://draft.art.test/>; rel="canonical"` {
		t.Errorf("the published version beside a staged one: Link = %q, want its published address", rec.Header().Get("Link"))
	}
}
