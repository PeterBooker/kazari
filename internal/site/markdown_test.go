package site

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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

func TestMarkdownTitle(t *testing.T) {
	page, ok := MarkdownPage("a.md", []byte("# Use `kazari publish` &amp; \\*more\\*\n"))
	if !ok {
		t.Fatal("MarkdownPage: not rendered")
	}
	if want := "<title>Use kazari publish &amp; *more*</title>"; !strings.Contains(string(page), want) {
		t.Errorf("MarkdownPage title: the page lacks %q: %s", want, page)
	}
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

func TestMarkdownIndex(t *testing.T) {
	fx := newFixture(t)
	fx.add(t, "readme", 30, 1, nil, []testFile{
		{"index.md", "text/markdown; charset=utf-8", testMarkdown},
		{"docs/index.md", "text/markdown; charset=utf-8", "# Docs\n"},
	})
	h := fx.handler(Options{})
	tests := []struct {
		name   string
		target string
		accept []string
		file   string
		page   bool
	}{
		{"browser at the root", "/", browser["Accept"], "index.md", true},
		{"script at the root", "/", nil, "index.md", false},
		{"anything at the root", "/", []string{"*/*"}, "index.md", false},
		{"browser at a directory", "/docs/", browser["Accept"], "docs/index.md", true},
		{"script at a directory", "/docs/", nil, "docs/index.md", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, "readme.art.test", tt.target, http.Header{"Accept": tt.accept})
			if rec.Code != 200 {
				t.Fatalf("GET %s with Accept %q = %d, want 200", tt.target, tt.accept, rec.Code)
			}
			tag, ct := fx.hash("readme", 1, tt.file), "text/markdown; charset=utf-8"
			if tt.page {
				tag, ct = tag+markdownTag, "text/html; charset=utf-8"
			}
			checkHeaders(t, rec, map[string]string{"Content-Type": ct, "ETag": `"` + tag + `"`})
			if got := rec.Header().Values("Vary"); !strings.Contains(strings.Join(got, ","), "Accept") {
				t.Errorf("GET %s Vary = %q, want Accept", tt.target, got)
			}
		})
	}
	if rec := do(t, h, http.MethodGet, "readme.art.test", "/", browser); !strings.Contains(rec.Body.String(), `<h1 id="q3-report">`) {
		t.Errorf("GET / as a browser = %q, want index.md rendered", rec.Body.String())
	}
	if rec := do(t, h, http.MethodGet, "readme.art.test", "/", nil); rec.Body.String() != testMarkdown {
		t.Errorf("GET / without Accept = %q, want index.md as stored", rec.Body.String())
	}
	checkClosed(t, fx)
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

func TestRenderable(t *testing.T) {
	rows := func(row string, n int) string { return strings.Repeat(row+"\n", n) }
	tests := []struct {
		name string
		doc  string
		want bool
	}{
		{"prose", testMarkdown, true},
		{"table of 2,000 rows", "| a | b | c |\n| - | - | - |\n" + rows("| 1 | 2 | 3 |", 2000), true},
		{"list of 3,000 items in bold", rows("- **Fixed** the `thing` in snake_case_name", 3000), true},
		{"numbered list in bold", "1. **a**\n" + rows("2. **b** and `c`", 500), true},
		{"quote in a quote in a list", "> > - 1. text", true},
		{"rule of spaced dashes", strings.Repeat("- ", 20), true},
		{"headings in bold", rows("# **a** and _b_", 3000), true},
		{"links", strings.Repeat("[a](b) ", 5000), true},
		{"rows padded to a wide header", "|" + strings.Repeat("a|", 256) + "\n|" + strings.Repeat("-|", 256) + "\n" + rows("|", 8000), false},
		{"quotes nested on a line", strings.Repeat(">", 33) + " a", false},
		{"lists nested on a line", strings.Repeat("- ", 33) + "a", false},
		{"quotes and lists nested on a line", strings.Repeat("> - ", 17) + "a", false},
		{"brackets that open nothing", strings.Repeat("[a](", 5001), false},
		{"brackets across lines", strings.Repeat("][\n", 5001), false},
		{"emphasis that closes nothing", strings.Repeat("*a_b ", 2001), false},
		{"emphasis across the lines of a paragraph", rows("*a_b", 2001), false},
		{"emphasis in a quote", rows("> *a_b", 2001), false},
		{"emphasis in the lines of a numbered item", "text\n" + rows("2. *a_b", 2001), false},
		{"emphasis in indented lines", "text\n" + rows("    - *a_b", 2001), false},
		{"code that closes nothing", strings.Repeat("``\\ ", 2001), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderable([]byte(tt.doc)); got != tt.want {
				t.Errorf("renderable(%d bytes) = %v, want %v", len(tt.doc), got, tt.want)
			}
		})
	}
}

func TestRenderMarkdownStopsAtAPageTooLong(t *testing.T) {
	doc := "[x]: /" + strings.Repeat("u", 4000) + "\n\n" + strings.Repeat("[x] ", 4000)
	if page, ok := renderMarkdown([]byte(doc), "x.md"); ok || page != nil {
		t.Errorf("renderMarkdown of a text that expands to 16 MiB gave %d bytes, want it refused", len(page))
	}
	if _, ok := renderMarkdown([]byte(strings.Repeat("a", maxMarkdownSize+1)), "x.md"); ok {
		t.Error("renderMarkdown rendered a text over the size that is rendered")
	}
}

func TestMarkdownOutsideTheBoundsIsSentAsStored(t *testing.T) {
	fx := newFixture(t)
	wide := "|" + strings.Repeat("a|", 256) + "\n|" + strings.Repeat("-|", 256) + "\n" + strings.Repeat("|\n", 8000)
	fx.add(t, "notes", 30, 1, nil, []testFile{{"wide.md", "text/markdown; charset=utf-8", wide}})
	h := fx.handler(Options{})
	for i := range 3 {
		rec := do(t, h, http.MethodGet, "notes.art.test", "/wide.md", browser)
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/markdown; charset=utf-8" || rec.Header().Get("Vary") == "" {
			t.Fatalf("request %d: %d %q with Vary %q, want the stored file", i+1, rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Vary"))
		}
	}
	// The first request reads the file to judge it and again to send it; the
	// judgement is kept.
	if fx.blobs.opens != 4 {
		t.Errorf("3 requests opened the file %d times, want 4", fx.blobs.opens)
	}
	checkClosed(t, fx)
}

func TestMarkdownRevalidatesWithoutRendering(t *testing.T) {
	fx := markdownFixture(t)
	h := fx.handler(Options{})
	tag := fx.hash("notes", 1, "long.md") + markdownTag
	for _, tt := range []struct{ name, inm, encoding, etag string }{
		{"the page", `"` + tag + `"`, "", `"` + tag + `"`},
		{"the page in a coding", `"` + tag + `-br"`, "br, gzip", `"` + tag + `-br"`},
	} {
		hd := browser.Clone()
		hd.Set("If-None-Match", tt.inm)
		if tt.encoding != "" {
			hd.Set("Accept-Encoding", tt.encoding)
		}
		rec := do(t, h, http.MethodGet, "notes.art.test", "/long.md", hd)
		if rec.Code != http.StatusNotModified || rec.Header().Get("ETag") != tt.etag {
			t.Errorf("%s: %d with ETag %q, want 304 and %q", tt.name, rec.Code, rec.Header().Get("ETag"), tt.etag)
		}
		checkHeaders(t, rec, map[string]string{"Cache-Control": cacheLatest, "X-Robots-Tag": "noindex"})
	}
	if fx.blobs.opens != 0 {
		t.Errorf("the revalidations opened the file %d times, want 0", fx.blobs.opens)
	}
	hd := browser.Clone()
	hd.Set("If-None-Match", `"`+tag+`-br"`)
	if rec := do(t, h, http.MethodGet, "notes.art.test", "/long.md", hd); rec.Code != 200 {
		t.Errorf("revalidating a coding the request does not accept = %d, want 200", rec.Code)
	}
}

func TestMarkdownBusyIsSentAsStored(t *testing.T) {
	fx := markdownFixture(t)
	h := fx.handler(Options{}).(*handler)
	h.renders <- struct{}{}
	rec := do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser)
	if rec.Code != 200 || rec.Body.String() != testMarkdown {
		t.Errorf("with the slot taken: %d %q, want the stored file", rec.Code, rec.Header().Get("Content-Type"))
	}
	<-h.renders
	rec = do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "<!doctype html>") {
		t.Errorf("with the slot free again: %d %q, want the page: being busy is not remembered", rec.Code, rec.Header().Get("Content-Type"))
	}
}

// The slot is free by the time a page is sent: a request that follows another
// is not sent the stored file because the rendering before it has yet to let go.
func TestMarkdownSlotIsFreeOnceAPageIsSent(t *testing.T) {
	fx := markdownFixture(t)
	// Without the cache of encoded files, so that every request renders.
	h := NewHandler(fx.res, fx.blobs, Options{BaseDomain: testBase, Logger: slog.New(slog.NewTextHandler(fx.logs, nil))}).(*handler)
	for i := range 2000 {
		rec := do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser)
		if n := len(h.renders); n != 0 || !strings.HasPrefix(rec.Body.String(), "<!doctype html>") {
			t.Fatalf("request %d: %d slots held after %q was sent, want none and a page", i, n, rec.Header().Get("Content-Type"))
		}
	}
}

// A rendering that outruns its budget cannot be stopped: the request stops
// waiting and the rendering keeps the slot until it ends.
func TestMarkdownBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := markdownFixture(t)
		h := NewHandler(fx.res, fx.blobs, Options{BaseDomain: testBase, Logger: slog.New(slog.NewTextHandler(fx.logs, nil))}).(*handler)
		release := make(chan struct{})
		var calls atomic.Int32
		h.render = func(src []byte, name string) ([]byte, bool) {
			calls.Add(1)
			<-release
			return renderMarkdown(src, name)
		}
		start := time.Now()
		rec := do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser)
		if rec.Code != 200 || rec.Body.String() != testMarkdown {
			t.Errorf("a rendering that does not end: %d %q, want the stored file", rec.Code, rec.Header().Get("Content-Type"))
		}
		if waited := time.Since(start); waited != markdownBudget {
			t.Errorf("the request waited %s, want the budget of %s", waited, markdownBudget)
		}
		if !strings.Contains(fx.logs.String(), "took too long to render") {
			t.Errorf("the log does not say the file took too long: %s", fx.logs.String())
		}
		rec = do(t, h, http.MethodGet, "notes.art.test", "/long.md", browser)
		if rec.Code != 200 || strings.HasPrefix(rec.Body.String(), "<!doctype html>") || calls.Load() != 1 {
			t.Errorf("another file while the first still renders: %d, %d renderings; want the stored file and no second rendering", rec.Code, calls.Load())
		}
		close(release)
		synctest.Wait()
		rec = do(t, h, http.MethodGet, "notes.art.test", "/long.md", browser)
		if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "<!doctype html>") {
			t.Errorf("once the first rendering ended: %d, want the page", rec.Code)
		}
	})
}

func TestMarkdownRendererPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := markdownFixture(t)
		h := NewHandler(fx.res, fx.blobs, Options{BaseDomain: testBase, Logger: slog.New(slog.NewTextHandler(fx.logs, nil))}).(*handler)
		h.render = func([]byte, string) ([]byte, bool) { panic("renderer bug") }
		rec := do(t, h, http.MethodGet, "notes.art.test", "/report.md", browser)
		if rec.Code != 200 || rec.Body.String() != testMarkdown {
			t.Errorf("a renderer that panics: %d, want the stored file", rec.Code)
		}
		if !strings.Contains(fx.logs.String(), "renderer bug") {
			t.Errorf("the log does not hold the panic: %s", fx.logs.String())
		}
		synctest.Wait()
		if len(h.renders) != 0 {
			t.Error("the panic kept the rendering slot")
		}
	})
}

func TestMarkdownOnAVersionHost(t *testing.T) {
	fx := markdownFixture(t)
	h := fx.handler(Options{URL: testURL})
	rec := do(t, h, http.MethodGet, "notes--v1.art.test", "/report.md", browser)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "<!doctype html>") {
		t.Fatalf("the page on a version host = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	checkHeaders(t, rec, map[string]string{
		"Cache-Control": "public, max-age=31536000, immutable",
		"Link":          `<https://notes.art.test/report.md>; rel="canonical"`,
	})
	hd := browser.Clone()
	hd.Set("If-None-Match", rec.Header().Get("ETag"))
	rec = do(t, h, http.MethodGet, "notes--v1.art.test", "/report.md", hd)
	if rec.Code != http.StatusNotModified || rec.Header().Get("Link") == "" {
		t.Errorf("revalidating it = %d with Link %q, want 304 and the canonical link", rec.Code, rec.Header().Get("Link"))
	}
}
