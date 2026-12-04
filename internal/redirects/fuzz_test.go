package redirects_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/redirects"
)

func FuzzParse(f *testing.F) {
	for _, file := range []string{
		"/old /new\n/blog/* /news/:splat 302\n",
		"/u/:name/posts/:id /posts/:id?by=:name 302 # comment\n",
		"/app/* /app.html 200\n/out/* https://example.com:8443/docs/:splat\n",
		"/go/* /:splat\n/* /:splat/x 302\n",
		"/a /b 301!\n/store id=:id /x\nhttps://a.test/x /y\n/x //y\n",
		"", "\r\n\t#\n", "/ /",
	} {
		f.Add(file, "/blog/2026/post")
		f.Add(file, "/go//example.com")
	}
	f.Fuzz(func(t *testing.T, file, path string) {
		rules, problems := redirects.Parse([]byte(file))
		if rules.Len() > redirects.MaxRules {
			t.Errorf("Parse kept %d rules, want at most %d", rules.Len(), redirects.MaxRules)
		}
		lines := strings.Count(file, "\n") + 1
		for _, p := range problems {
			if p.Line < 1 || p.Line > lines || p.Message == "" {
				t.Errorf("Parse(%q) reported %+v in %d lines", file, p, lines)
			}
		}
		again, _ := redirects.Parse([]byte(file))
		got, ok := rules.Match(path)
		if got2, ok2 := again.Match(path); ok != ok2 || cmp.Diff(got, got2) != "" {
			t.Errorf("Match(%q) = %+v, %v then %+v, %v for the same file %q", path, got, ok, got2, ok2, file)
		}
		if !ok {
			return
		}
		if got.Status != 200 && got.Status != 301 && got.Status != 302 {
			t.Errorf("Match(%q).Status = %d", path, got.Status)
		}
		for i := 0; i < len(got.Location); i++ {
			if c := got.Location[i]; c <= 0x20 || c == 0x7f {
				t.Fatalf("Match(%q).Location = %q holds the byte %#x", path, got.Location, c)
			}
		}
		u, err := url.Parse(got.Location)
		if err != nil {
			t.Fatalf("Match(%q).Location = %q: %v", path, got.Location, err)
		}
		if u.Scheme == "http" || u.Scheme == "https" {
			if got.Status == 200 || u.Host == "" || !strings.Contains(file, u.Host) {
				t.Errorf("Match(%q) = %+v with the file %q, want a redirect to a host the file names", path, got, file)
			}
			return
		}
		if u.Scheme != "" || u.Host != "" || !strings.HasPrefix(got.Location, "/") ||
			strings.HasPrefix(got.Location, "//") || strings.HasPrefix(got.Location, `/\`) {
			t.Errorf("Match(%q).Location = %q with the file %q, want a path in the site", path, got.Location, file)
		}
	})
}
