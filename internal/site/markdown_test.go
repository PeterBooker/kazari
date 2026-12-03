package site

import (
	"bytes"
	"compress/gzip"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
)

const testMarkdown = "# Q3 *report*\n\nRevenue rose, see [the notes](notes.md).\n\n" +
	"| Region | Revenue |\n| :-- | --: |\n| North | 12 |\n\n" +
	"- [x] done\n- [ ] open\n\n" +
	"<script>alert(1)</script>\n\n[bad](javascript:alert(1)) ~~old~~ https://example.com\n"

var browser = http.Header{"Accept": {"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"}}

func markdownFixture(t *testing.T) *fixture {
	t.Helper()
	fx := newFixture(t)
	fx.add(t, "notes", 30, 1, nil, []testFile{
		{"index.html", "text/html", "index"},
		{"report.md", "text/markdown; charset=utf-8", testMarkdown},
		{"docs/Notes.MARKDOWN", "text/plain; charset=utf-8", "plain words, no heading\n"},
		{"long.md", "text/markdown; charset=utf-8", "# Long\n\n" + strings.Repeat("A paragraph of text that repeats.\n\n", 200)},
		{"huge.md", "text/markdown; charset=utf-8", "# Huge\n\n" + strings.Repeat("x", maxMarkdownSize)},
		{"readme.txt", "text/plain; charset=utf-8", "# not markdown\n"},
	})
	return fx
}

func TestMarkdownAsAPage(t *testing.T) {
	fx := markdownFixture(t)
	h := fx.handler(Options{DefaultCSP: testCSP})
	rec := do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser)
	if rec.Code != 200 {
		t.Fatalf("GET /report.md as a browser = %d, want 200", rec.Code)
	}
	checkHeaders(t, rec, map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Content-Security-Policy": testCSP,
		"Cache-Control":           cacheLatest,
		"X-Robots-Tag":            "noindex",
		"X-Content-Type-Options":  "nosniff",
		"ETag":                    `"` + fx.hash("notes", 1, "report.md") + markdownTag + `"`,
	})
	if got := rec.Header().Values("Vary"); !strings.Contains(strings.Join(got, ","), "Accept") {
		t.Errorf("Vary = %q, want Accept", got)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<title>Q3 report</title>",
		`<h1 id="q3-report">Q3 <em>report</em></h1>`,
		`<a href="notes.md">the notes</a>`,
		`<th align="left">Region</th>`, `<td align="right">12</td>`,
		`<input checked="" disabled="" type="checkbox"`,
		"<del>old</del>",
		`<a href="https://example.com">https://example.com</a>`,
		`<main class="prose">`, ".prose h1",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, bad := range []string{"<script", "javascript:", `style="`} {
		if strings.Contains(body, bad) {
			t.Errorf("the page holds %q", bad)
		}
	}
	checkClosed(t, fx)
}

func TestMarkdownAsStored(t *testing.T) {
	fx := markdownFixture(t)
	h := fx.handler(Options{})
	tests := []struct {
		name   string
		target string
		accept []string
		page   bool
	}{
		{"browser", "/report.md", browser["Accept"], true},
		{"no field", "/report.md", nil, false},
		{"anything", "/report.md", []string{"*/*"}, false},
		{"markdown", "/report.md", []string{"text/markdown, text/html;q=0.5"}, false},
		{"markdown and a page alike", "/report.md", []string{"text/markdown, text/html"}, true},
		{"page refused", "/report.md", []string{"text/html;q=0, */*"}, false},
		{"other extension and case", "/docs/Notes.MARKDOWN", browser["Accept"], true},
		{"over the size rendered", "/huge.md", browser["Accept"], false},
		{"another kind of file", "/readme.txt", browser["Accept"], false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, "notes.art.test", tt.target, http.Header{"Accept": tt.accept})
			if rec.Code != 200 {
				t.Fatalf("GET %s = %d, want 200", tt.target, rec.Code)
			}
			if got := strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html"); got != tt.page {
				t.Errorf("GET %s with Accept %q: Content-Type = %q, want a page %v", tt.target, tt.accept, rec.Header().Get("Content-Type"), tt.page)
			}
			if got := strings.HasPrefix(rec.Body.String(), "<!doctype html>"); got != tt.page {
				t.Errorf("GET %s with Accept %q: a page %v, want %v", tt.target, tt.accept, got, tt.page)
			}
		})
	}
	rec := do(t, h, http.MethodGet, "notes.art.test", "/report.md", nil)
	if rec.Body.String() != testMarkdown {
		t.Errorf("the file as stored = %q, want its bytes", rec.Body.String())
	}
	checkHeaders(t, rec, map[string]string{
		"Content-Type": "text/markdown; charset=utf-8",
		"ETag":         `"` + fx.hash("notes", 1, "report.md") + `"`,
		"Vary":         "Accept",
	})
	rec = do(t, h, http.MethodGet, "notes.art.test", "/docs/Notes.MARKDOWN", browser)
	if !strings.Contains(rec.Body.String(), "<title>Notes.MARKDOWN</title>") {
		t.Errorf("a file without a heading is not titled by its name: %s", rec.Body.String())
	}
}

func TestMarkdownConditionalAndEncoded(t *testing.T) {
	fx := markdownFixture(t)
	h := fx.handler(Options{})
	tag := fx.hash("notes", 1, "long.md") + markdownTag

	plain := do(t, h, http.MethodGet, "notes.art.test", "/long.md", browser)
	if plain.Header().Get("ETag") != `"`+tag+`"` || plain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("without Accept-Encoding: ETag %q, Content-Encoding %q", plain.Header().Get("ETag"), plain.Header().Get("Content-Encoding"))
	}
	with := func(extra http.Header) http.Header {
		hd := browser.Clone()
		maps.Copy(hd, extra)
		return hd
	}
	rec := do(t, h, http.MethodGet, "notes.art.test", "/long.md", with(http.Header{"If-None-Match": {`"` + tag + `"`}}))
	if rec.Code != http.StatusNotModified {
		t.Errorf("revalidating the page = %d, want 304", rec.Code)
	}
	rec = do(t, h, http.MethodGet, "notes.art.test", "/long.md",
		with(http.Header{"If-None-Match": {`"` + fx.hash("notes", 1, "long.md") + `"`}}))
	if rec.Code != 200 {
		t.Errorf("revalidating the page with the stored file's ETag = %d, want 200", rec.Code)
	}

	gz := do(t, h, http.MethodGet, "notes.art.test", "/long.md", with(http.Header{"Accept-Encoding": {"gzip"}}))
	if gz.Code != 200 || gz.Header().Get("Content-Encoding") != "gzip" || gz.Header().Get("ETag") != `"`+tag+`-gzip"` {
		t.Fatalf("with gzip: %d, Content-Encoding %q, ETag %q", gz.Code, gz.Header().Get("Content-Encoding"), gz.Header().Get("ETag"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain.Body.Bytes()) {
		t.Errorf("the gzip body decodes to %d bytes that differ from the %d sent plain", len(got), plain.Body.Len())
	}
	rec = do(t, h, http.MethodGet, "notes.art.test", "/long.md",
		with(http.Header{"Accept-Encoding": {"gzip"}, "If-None-Match": {`"` + tag + `-gzip"`}}))
	if rec.Code != http.StatusNotModified {
		t.Errorf("revalidating the gzip page = %d, want 304", rec.Code)
	}
	rec = do(t, h, http.MethodHead, "notes.art.test", "/long.md", browser)
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") == "" {
		t.Errorf("HEAD = %d with %d bytes and Content-Length %q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Length"))
	}
	checkClosed(t, fx)
}

func TestMarkdownRenderedOnce(t *testing.T) {
	fx := markdownFixture(t)
	h := fx.handler(Options{})
	for range 3 {
		if rec := do(t, h, http.MethodGet, "notes.art.test", "/long.md", browser); rec.Code != 200 {
			t.Fatalf("GET /long.md = %d, want 200", rec.Code)
		}
	}
	if fx.blobs.opens != 1 {
		t.Errorf("3 requests for the page opened the file %d times, want 1", fx.blobs.opens)
	}
}

func TestMarkdownWithoutACache(t *testing.T) {
	fx := markdownFixture(t)
	h := NewHandler(fx.res, fx.blobs, Options{BaseDomain: testBase})
	rec := do(t, h, http.MethodGet, "notes.art.test", "/long.md", http.Header{"Accept": browser["Accept"], "Accept-Encoding": {"gzip"}})
	if rec.Code != 200 || rec.Header().Get("Content-Encoding") != "" || !strings.Contains(rec.Body.String(), `<h1 id="long">Long</h1>`) {
		t.Errorf("without a compression cache: %d, Content-Encoding %q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
}

func TestMarkdownCountsAsAView(t *testing.T) {
	fx := markdownFixture(t)
	v := &fakeViews{}
	h := fx.handler(Options{Views: v})
	do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser)
	do(t, h, http.MethodGet, "notes.art.test", "/report.md", nil)
	if len(v.hits) != 1 || v.hits[0].Path != "report.md" {
		t.Errorf("views recorded %+v, want the one request that got a page", v.hits)
	}
}

func TestMarkdownOnAGatedPage(t *testing.T) {
	fx := markdownFixture(t)
	fx.res.latest["notes"].Visibility = artifact.Members
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g})
	if rec := do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser); rec.Code != http.StatusUnauthorized {
		t.Errorf("a members page's Markdown without access = %d, want the gate's 401", rec.Code)
	}
	g.allow = true
	rec := do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser)
	if rec.Code != 200 {
		t.Fatalf("with access = %d, want 200", rec.Code)
	}
	checkHeaders(t, rec, map[string]string{"Cache-Control": cacheGated, "Content-Type": "text/html; charset=utf-8"})
}
