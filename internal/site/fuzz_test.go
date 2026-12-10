package site_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/site"
)

func FuzzParseHost(f *testing.F) {
	for _, host := range []string{"demo.art.test", "demo--v3.art.test", "demo--v123456789.art.test", "demo.art.test:8443",
		"DeMo--V2.ART.Test", "demo.art.test.", "my-demo-1--v4.art.test", "nav2.art.test", "api.art.test", "art.test", ".art.test",
		"demo--v0.art.test", "demo--v03.art.test", "demo--v1234567890.art.test", "demo--vx.art.test", "demo--v.art.test",
		"de--mo--v2.art.test", "demo--v1--v2.art.test", "--v2.art.test", "ab.art.test", "-demo.art.test", "de_mo.art.test",
		"a.demo.art.test", "demoart.test", "demo.art.test:1:2", "[::1]:8080", "[demo.art.test]:80", "",
		"demo--review.art.test", "demo--v3--review.art.test", "Demo--V12--Review.art.test:8443", "demo--review--review.art.test",
		"demo--review--v3.art.test", "--review.art.test", "review--review.art.test", "peer-review.art.test"} {
		f.Add(host, "art.test")
	}
	f.Add("demo.art.test", "ART.TEST")
	f.Add("demo.art.test", "art.test.")
	f.Add("demo.art.test", "")
	f.Fuzz(func(t *testing.T, host, base string) {
		h, ok := site.ParseHost(host, base)
		if !ok {
			if h != (site.Host{}) {
				t.Errorf("ParseHost(%q, %q) = %+v, false; want the zero Host", host, base, h)
			}
			return
		}
		if err := artifact.ValidateSlug(h.Slug, nil); err != nil {
			t.Errorf("ParseHost(%q, %q) = %q, which is no slug: %v", host, base, h.Slug, err)
		}
		if h.Version < 0 || h.Version > 999999999 {
			t.Errorf("ParseHost(%q, %q) = version %d, want 0 to 999999999", host, base, h.Version)
		}
		// A base domain holds no port, and a host under one that does cannot be
		// written back.
		if strings.Contains(base, ":") {
			return
		}
		canonical := h.Label() + "." + base
		if again, ok := site.ParseHost(canonical, base); !ok || again != h {
			t.Errorf("ParseHost(%q, %q) = %+v, %v; want %+v, true", canonical, base, again, ok, h)
		}
	})
}

// Review adds one tag and changes no other byte: before a </body> end tag, or
// after the last byte.
func FuzzReviewed(f *testing.F) {
	for _, page := range []string{
		"<!doctype html><html><body><h1>Plans</h1></body></html>", "<p>no body tag", "",
		`<body><script>var s = "</body>";</script><p>x</p></body>`, "<body>x<!-- </body> -->y", "<body>x</body><!-- never closed </body>",
		"<BODY>x</BODY ></HTML>", "<body>a</body><p>late</p></body>", "<body><textarea></body></textarea>", "<style>a{content:'</body>'}</style>",
		"<body></body\n class=x>", "</body", "</body></body></body>", "<body>\x00</body>", "\xff\xfe</body>\xff", "<plaintext></body>",
		"<svg><body></body></svg>", "<template></body></template>", "<body><script></body>",
	} {
		f.Add(page, "index.html")
	}
	f.Add("<body></body>", `a"b<c>&.html`)
	f.Fuzz(func(t *testing.T, page, file string) {
		src := []byte(page)
		got, at := site.Reviewed(src, file)
		script := site.ReviewScript(file)
		if at < 0 || at > len(src) {
			t.Fatalf("Reviewed(%q) put the script at %d of %d bytes", page, at, len(src))
		}
		if want := string(src[:at]) + string(script) + string(src[at:]); string(got) != want {
			t.Errorf("Reviewed(%q) = %q, want every byte of the page with the script at %d", page, got, at)
		}
		if at < len(src) && !strings.HasPrefix(strings.ToLower(string(src[at:])), "</body") {
			t.Errorf("Reviewed(%q) put the script at %d, before %q, which is no </body> end tag", page, at, src[at:])
		}
		if again, at2 := site.Reviewed(src, file); at2 != at || string(again) != string(got) {
			t.Errorf("Reviewed(%q) put the script at %d and then at %d", page, at, at2)
		}
		// The tag holds the file's name as text, never as markup.
		if n := strings.Count(string(script), "<"); n != 2 {
			t.Errorf("the review script for the file %q is %q, with %d tags' worth of <", file, script, n-1)
		}
	})
}

func FuzzAcceptEncoding(f *testing.F) {
	for _, v := range []string{"", "gzip", "x-gzip", "*", "GZIP", "gzip;q=0", "gzip; q=0.5", "gzip;q=1.000", "gzip;q=1.5",
		"gzip;q=0.0001", "gzip;q=", "gzip;level=1", "gzip;;q=1", "br, gzip;q=0, *", "*;q=0", "*;Q=0.3, gzip;q=0",
		"deflate, gzip;q=1.0, *;q=0.5", " , ,gzip ,", "identity", "gzip;q=0;q=1", "gzip;q=-0", "gzip;q=0x1", "gzip;q=1e0",
		"br;q=0.9, zstd;q=0.9, gzip;q=0.8", "gzip, deflate, br, zstd", "identity;q=1, br;q=0.5", "zstd;q=0, *", "BR"} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, v string) {
		lower := strings.ToLower(v)
		for _, name := range []string{"br", "zstd", "gzip"} {
			got := site.AcceptWeight([]string{v}, name)
			if got < 0 || got > 1 {
				t.Errorf("AcceptWeight(%q, %s) = %v, want a weight from 0 to 1", v, name, got)
			}
			if got > 0 && !strings.Contains(lower, name) && !strings.Contains(lower, "*") {
				t.Errorf("AcceptWeight(%q, %s) = %v, from a field that names neither %s nor *", v, name, got, name)
			}
			if upper := asciiUpper(v); site.AcceptWeight([]string{upper}, name) != got {
				t.Errorf("AcceptWeight(%q, %s) = %v, but %v for %q", v, name, got, site.AcceptWeight([]string{upper}, name), upper)
			}
			if w := site.AcceptWeight([]string{v, name}, name); w != 1 {
				t.Errorf("AcceptWeight(%q, %q, %s) = %v, want 1", v, name, name, w)
			}
		}
	})
}

func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

func FuzzNoneMatch(f *testing.F) {
	hash := strings.Repeat("ab", 32)
	for _, v := range []string{"", "*", `"x"`, `W/"x"`, `"x", "y"`, `"x`, `W/`, `W/x`, `,,"x",`, `"a,b"`,
		`"` + hash + `-gzip"`, `W/"` + hash + `-gzip"`, `"` + hash + `"`, ` "x" , *`} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, v string) {
		etag := site.CodingETag(hash, "gzip")
		got := site.NoneMatch([]string{v}, etag)
		if got && !strings.Contains(v, "*") && !strings.Contains(v, etag) {
			t.Errorf("NoneMatch(%q, %s) = true, which holds neither * nor the tag", v, etag)
		}
		if !site.NoneMatch([]string{v, etag}, etag) {
			t.Errorf("NoneMatch(%q, %s) on a second line = false, want true", v, etag)
		}
		if site.Match([]string{v}, etag) && !got {
			t.Errorf("Match(%q, %s) = true but NoneMatch = false; a strong match is also a weak one", v, etag)
		}
		if site.NoneMatch(nil, etag) {
			t.Errorf("NoneMatch(nil, %s) = true, want false", etag)
		}
	})
}

// A request Revalidated answers for is one http.ServeContent answers with a 304,
// whatever else it carries; a browser's own form of it is among them.
func FuzzRevalidated(f *testing.F) {
	etag := `"` + strings.Repeat("ab", 32) + `"`
	for _, inm := range []string{etag, "W/" + etag, "w/" + etag, " " + etag, etag + ",", `"other", ` + etag, `"a b", ` + etag, "*", `"other"`, ""} {
		for _, im := range []string{"", etag, "W/" + etag, "*", `"other"`, " ", ","} {
			f.Add(false, inm, im, "", "", "", "")
		}
	}
	f.Add(true, etag, "", "Sat, 01 Jan 2000 00:00:00 GMT", "Fri, 01 Jan 2100 00:00:00 GMT", `"other"`, "bytes=0-3")
	f.Add(false, "W/"+etag, "", "", "Sat, 01 Jan 2000 00:00:00 GMT", "Sat, 01 Jan 2000 00:00:00 GMT", "bytes=9-")
	f.Fuzz(func(t *testing.T, head bool, inm, im, unmodified, modified, ifRange, ranges string) {
		method := http.MethodGet
		if head {
			method = http.MethodHead
		}
		r := httptest.NewRequest(method, "/", nil)
		for name, v := range map[string]string{"If-None-Match": inm, "If-Match": im, "If-Unmodified-Since": unmodified,
			"If-Modified-Since": modified, "If-Range": ifRange, "Range": ranges} {
			if v != "" {
				r.Header.Set(name, v)
			}
		}
		got := site.Revalidated(r, etag)
		if im == "" && (inm == etag || inm == "W/"+etag) && !got {
			t.Errorf("Revalidated(%s with %v, %s) = false, want true", method, r.Header, etag)
		}
		if !got {
			return
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("ETag", etag)
		http.ServeContent(rec, r, "", time.Time{}, strings.NewReader("the file"))
		if rec.Code != http.StatusNotModified {
			t.Errorf("Revalidated(%s with %v, %s) = true, but ServeContent answers %d", method, r.Header, etag, rec.Code)
		}
	})
}

var dataImage = regexp.MustCompile(`^data:image/(png|gif|jpeg|webp);`)

func FuzzRenderMarkdown(f *testing.F) {
	for _, doc := range []string{
		"# Title\n\ntext with [a link](notes.md) and ~~old~~ words\n",
		"| a | b |\n| :-- | --: |\n| 1 | 2 |\n\n- [x] done\n- [ ] open\n",
		"<script>alert(1)</script>\n\n<img src=x onerror=alert(1)>\n\n[x](javascript:alert(1)) <javascript:alert(1)>\n",
		"![i](data:text/html;base64,PHNjcmlwdD4=) [v](vbscript:x) [d](DATA:text/html,x)\n",
		"```html\n</main></body><script>x</script>\n```\n\ntext[^1]\n\n[^1]: note\n",
		"# <b>bold</b> & \"quoted\" </title><script>x</script>\n", "", "\x00\xff# \n",
		"[a](data:image/png;base64,AAAA) [b](data:text/html,x) ![c](data:image/svg+xml,x)\n",
		"|a|b|c|\n|-|-|-|\n|\n|\n", ">>>>>>>>> a\n", "[a]([a]([a](\n",
	} {
		f.Add(doc, "notes.md")
	}
	f.Add("no heading", `</title><script>alert(1)</script>.md`)
	f.Fuzz(func(t *testing.T, doc, name string) {
		page, ok := site.RenderMarkdown([]byte(doc), name)
		if !ok {
			if len(page) != 0 {
				t.Errorf("RenderMarkdown(%q, %q) refused the text and still gave %d bytes", doc, name, len(page))
			}
			if len(doc) <= site.MaxMarkdownSize && site.Renderable([]byte(doc)) && len(doc) < 1<<10 {
				t.Errorf("RenderMarkdown(%q, %q) refused a short text that is within the bounds", doc, name)
			}
			return
		}
		if len(page) > site.MaxMarkdownPage+64<<10 {
			t.Errorf("RenderMarkdown gave a page of %d bytes, want at most the %d of a document and the page around it", len(page), site.MaxMarkdownPage)
		}
		head, body, ok := strings.Cut(string(page), `<main class="prose">`)
		if !ok || !strings.HasSuffix(body, "</main>\n</body>\n</html>\n") {
			t.Fatalf("RenderMarkdown(%q, %q) is no whole page: %q", doc, name, page)
		}
		if strings.Count(head, "<title>") != 1 || strings.Count(head, "</title>") != 1 || strings.Count(head, "<script") != 0 {
			t.Errorf("RenderMarkdown(%q, %q) breaks out of the title: %q", doc, name, head)
		}
		z := html.NewTokenizer(strings.NewReader(body))
		for {
			tt := z.Next()
			if tt == html.ErrorToken {
				break
			}
			if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
				continue
			}
			tag, hasAttr := z.TagName()
			switch string(tag) {
			case "script", "style", "iframe", "object", "embed", "form", "link", "meta", "base":
				t.Fatalf("RenderMarkdown(%q) holds a <%s> element", doc, tag)
			}
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				key, val := string(k), strings.ToLower(strings.TrimSpace(string(v)))
				if strings.HasPrefix(key, "on") || key == "style" {
					t.Fatalf("RenderMarkdown(%q) holds the attribute %s", doc, key)
				}
				// goldmark lets a link carry an image as data, and nothing else.
				if (key == "href" || key == "src") && (strings.HasPrefix(val, "javascript:") || strings.HasPrefix(val, "vbscript:") ||
					strings.HasPrefix(val, "data:") && !dataImage.MatchString(val)) {
					t.Fatalf("RenderMarkdown(%q) links to %q", doc, val)
				}
			}
		}
	})
}

func FuzzWantsHTML(f *testing.F) {
	for _, v := range []string{"text/html,application/xhtml+xml,*/*;q=0.8", "*/*", "text/markdown, text/html;q=0.5",
		"text/html;q=0", "TEXT/HTML ; Q=0.3", "text/html;q=x", ",,;", ""} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, accept string) {
		got := site.WantsHTML([]string{accept})
		if got && !strings.Contains(strings.ToLower(accept), "text/html") {
			t.Errorf("WantsHTML(%q) = true for a field that does not name text/html", accept)
		}
		if again := site.WantsHTML(strings.Split(accept, ",")); again != got {
			t.Errorf("WantsHTML(%q) = %v as one value and %v split at its commas", accept, got, again)
		}
	})
}

func FuzzCanonicalLink(f *testing.F) {
	for _, p := range []string{"/", "/index.html", "/docs/", "/a b/<c>.html", "//docs//", "/a;b,c", "/caf\u00e9", "/x\"y",
		"/%2F", "/a/./b", "//example.com/", "/a?b#c", "/\xff", ""} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		const root = "https://demo.art.test/"
		got := site.CanonicalLink(root, p)
		target, ok := strings.CutPrefix(got, "<"+root)
		target, ok2 := strings.CutSuffix(target, `>; rel="canonical"`)
		if !ok || !ok2 {
			t.Fatalf("CanonicalLink(%q) = %q, want <%s...>; rel=\"canonical\"", p, got, root)
		}
		for i := 0; i < len(target); i++ {
			if c := target[i]; c <= 0x20 || c >= 0x7f || strings.IndexByte("<>\"?#\\", c) >= 0 {
				t.Fatalf("CanonicalLink(%q) = %q, whose target holds the byte %#x", p, got, c)
			}
		}
		if strings.HasPrefix(target, "/") || strings.Contains(target, "//") {
			t.Errorf("CanonicalLink(%q) = %q, whose target leaves the root or repeats a slash", p, got)
		}
	})
}
