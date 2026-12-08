package site

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/headers"
)

const testHeaders = `/fonts/*
  Access-Control-Allow-Origin: *
  Cache-Control: public, max-age=86400
/data.json
  Access-Control-Allow-Origin: https://app.example.com
  Access-Control-Expose-Headers: ETag
  Cache-Control: public, max-age=99999999999, stale-while-revalidate=60
/
  Link: </fonts/inter.woff2>; rel=preload; as=font
/*
  X-Robots-Tag: noarchive
/_headers
  Cache-Control: public
`

func headersFiles() []testFile {
	return []testFile{
		{"index.html", "text/html", "headers index"},
		{"404.html", "text/html", "headers not found"},
		{"data.json", "application/json", `{"a":1}`},
		{"fonts/inter.woff2", "font/woff2", "wOF2"},
		{headers.File, "text/plain", testHeaders},
	}
}

func TestOwnHeaders(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "own", 30, 1, nil, headersFiles())
	h := fx.handler(Options{DefaultCSP: testCSP, ImmutableMaxAge: 30 * 24 * time.Hour})
	tests := []struct {
		name   string
		host   string
		target string
		status int
		want   map[string]string
		robots []string
	}{
		{"a font for other sites", "own.art.test", "/fonts/inter.woff2", 200, map[string]string{
			"Access-Control-Allow-Origin": "*", "Cache-Control": "public, max-age=86400", "Link": "",
			"Content-Security-Policy": testCSP, "X-Content-Type-Options": "nosniff"}, []string{"noindex", "noarchive"}},
		{"a lifetime past the limit", "own.art.test", "/data.json", 200, map[string]string{
			"Access-Control-Allow-Origin": "https://app.example.com", "Access-Control-Expose-Headers": "ETag",
			"Cache-Control": "public, max-age=2592000, stale-while-revalidate=0"}, []string{"noindex", "noarchive"}},
		{"the root", "own.art.test", "/", 200, map[string]string{
			"Link": "</fonts/inter.woff2>; rel=preload; as=font", "Cache-Control": cacheLatest, "Access-Control-Allow-Origin": ""},
			[]string{"noindex", "noarchive"}},
		{"another path to the same file", "own.art.test", "/index.html", 200, map[string]string{"Link": "", "Cache-Control": cacheLatest},
			[]string{"noindex", "noarchive"}},
		{"version host", "own--v1.art.test", "/fonts/inter.woff2", 200, map[string]string{
			"Access-Control-Allow-Origin": "*", "Cache-Control": "public, max-age=86400"}, []string{"noindex", "noarchive"}},
		{"a miss", "own.art.test", "/missing", 404, map[string]string{"Cache-Control": cacheLatest, "Access-Control-Allow-Origin": ""},
			[]string{"noindex"}},
		{"the file is not a page", "own.art.test", "/_headers", 404, map[string]string{"Cache-Control": cacheLatest}, []string{"noindex"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rec := do(t, h, method, tt.host, tt.target, nil)
				if rec.Code != tt.status {
					t.Fatalf("%s %s = %d, want %d", method, tt.target, rec.Code, tt.status)
				}
				checkHeaders(t, rec, tt.want)
				if got := rec.Header().Values("X-Robots-Tag"); strings.Join(got, "|") != strings.Join(tt.robots, "|") {
					t.Errorf("%s %s X-Robots-Tag = %q, want %q", method, tt.target, got, tt.robots)
				}
			}
		})
	}
	checkClosed(t, fx)

	etag := `"` + fx.hash("own", 1, "fonts/inter.woff2") + `"`
	rec := do(t, h, http.MethodGet, "own.art.test", "/fonts/inter.woff2", http.Header{"If-None-Match": {etag}})
	if rec.Code != http.StatusNotModified {
		t.Fatalf("revalidation = %d, want 304", rec.Code)
	}
	checkHeaders(t, rec, map[string]string{"Access-Control-Allow-Origin": "*", "Cache-Control": "public, max-age=86400"})
}

func TestOwnHeadersOnAGatedPage(t *testing.T) {
	tests := []struct {
		name string
		gate func(p *artifact.Published)
	}{
		{"members", func(p *artifact.Published) { p.Visibility = artifact.Members }},
		{"staged", func(p *artifact.Published) { p.Staged = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t)
			fx.add(t, "own", 30, 1, nil, headersFiles())
			tt.gate(fx.res.latest["own"])
			h := fx.handler(Options{Gate: &fakeGate{allow: true}})
			rec := do(t, h, http.MethodGet, "own.art.test", "/data.json", nil)
			if rec.Code != 200 {
				t.Fatalf("GET /data.json = %d, want 200", rec.Code)
			}
			checkHeaders(t, rec, map[string]string{
				"Cache-Control":                 cacheGated,
				"Access-Control-Allow-Origin":   "",
				"Access-Control-Expose-Headers": "",
			})
			if got := rec.Header().Values("X-Robots-Tag"); strings.Join(got, "|") != "noindex|noarchive" {
				t.Errorf("X-Robots-Tag = %q, want noindex and noarchive", got)
			}
		})
	}
}

func TestOwnHeadersOnAnIndexablePage(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "own", 30, 1, map[string]string{artifact.MetaIndexable: "true"}, headersFiles())
	rec := do(t, fx.handler(Options{}), http.MethodGet, "own.art.test", "/", nil)
	if got := rec.Header().Values("X-Robots-Tag"); strings.Join(got, "|") != "noarchive" {
		t.Errorf("X-Robots-Tag = %q, want the file's noarchive alone", got)
	}
}

func TestOwnHeadersOnASinglePageApp(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "own", 30, 1, map[string]string{artifact.MetaSPA: "true"}, headersFiles())
	h := fx.handler(Options{})
	rec := do(t, h, http.MethodGet, "own.art.test", "/fonts/route", nil)
	if rec.Code != 200 || rec.Body.String() != "headers index" {
		t.Fatalf("GET /fonts/route = %d %q, want index.html", rec.Code, rec.Body.String())
	}
	checkHeaders(t, rec, map[string]string{"Access-Control-Allow-Origin": "*", "Link": ""})
}

func TestOwnHeadersParsedOnce(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "own", 30, 1, nil, []testFile{{headers.File, "text/plain", testHeaders}, {"empty.txt", "text/plain", ""}})
	h := fx.handler(Options{})
	for range 3 {
		if rec := do(t, h, http.MethodHead, "own.art.test", "/empty.txt", nil); rec.Code != 200 {
			t.Fatalf("HEAD /empty.txt = %d, want 200", rec.Code)
		}
	}
	if fx.blobs.opens != 4 {
		t.Errorf("3 requests opened %d blobs, want 4: the file each time and _headers once", fx.blobs.opens)
	}
}

func TestOwnHeadersTooLarge(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "own", 30, 1, nil, []testFile{
		{"index.html", "text/html", "index"},
		{headers.File, "text/plain", "/*\n  Link: </a>; rel=next\n" + strings.Repeat("#", headers.MaxBytes)},
	})
	rec := do(t, fx.handler(Options{}), http.MethodGet, "own.art.test", "/", nil)
	if rec.Code != 200 || rec.Header().Get("Link") != "" {
		t.Errorf("GET / with headers over %d bytes = %d with Link %q, want 200 and none", headers.MaxBytes, rec.Code, rec.Header().Get("Link"))
	}
}

// A version host names the published address as canonical, and the file's own
// Link stands beside it.
func TestOwnHeadersBesideTheCanonicalLink(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "own", 30, 1, nil, headersFiles())
	rec := do(t, fx.handler(Options{URL: testURL}), http.MethodGet, "own--v1.art.test", "/", nil)
	want := []string{`<https://own.art.test/>; rel="canonical"`, "</fonts/inter.woff2>; rel=preload; as=font"}
	if got := rec.Header().Values("Link"); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Link = %q, want %q", got, want)
	}
}

func TestOwnHeadersOnAMarkdownPage(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "own", 30, 1, nil, []testFile{
		{"notes.md", "text/markdown; charset=utf-8", "# Notes\n"},
		{headers.File, "text/plain", "/notes.md\n  Cache-Control: public, max-age=60\n"},
	})
	h := fx.handler(Options{})
	const want = "public, max-age=60"
	rec := do(t, h, http.MethodGet, "own.art.test", "/notes.md", browser)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "<!doctype html>") {
		t.Fatalf("GET /notes.md as a browser = %d %q, want the page", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Header().Get("Cache-Control"); got != want {
		t.Errorf("Cache-Control of the page = %q, want %q", got, want)
	}
	again := browser.Clone()
	again.Set("If-None-Match", rec.Header().Get("ETag"))
	rec = do(t, h, http.MethodGet, "own.art.test", "/notes.md", again)
	if got := rec.Header().Get("Cache-Control"); rec.Code != 304 || got != want {
		t.Errorf("revalidating the page = %d with Cache-Control %q, want 304 with %q", rec.Code, got, want)
	}
}

func TestSharedHeaderValuesAreNotWrittenTo(t *testing.T) {
	h := NewHandler(&fakeResolver{}, nil, Options{BaseDomain: testBase, DefaultCSP: "default-src 'self'"}).(*handler)
	for name, shared := range map[string][]string{
		"X-Content-Type-Options":  valNosniff,
		"Referrer-Policy":         valReferrer,
		"X-Robots-Tag":            valNoindex,
		"Cache-Control":           valCacheLatest,
		"Content-Security-Policy": h.defaultCSP,
	} {
		want := shared[0]
		// What a version's _headers does to a response that carries the value.
		hdr := http.Header{name: shared}
		hdr.Add(name, "added")
		if got := (http.Header{name: shared}).Values(name); len(got) != 1 || got[0] != want {
			t.Errorf("%s after Add on a response that shared it = %q, want [%q]", name, got, want)
		}
	}
}

func TestETagHeaderIsCanonical(t *testing.T) {
	if want := http.CanonicalHeaderKey("ETag"); etagHeader != want {
		t.Errorf("etagHeader = %q, want %q, the canonical form of ETag", etagHeader, want)
	}
}
