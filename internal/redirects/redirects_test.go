package redirects_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/redirects"
)

func TestMatch(t *testing.T) {
	const file = `
# moved pages
/old            /new
/temp           /elsewhere      302
/home           /               301   # the front page
/blog/*         /news/:splat    301
/u/:name/posts/:id  /posts/:id?by=:name  302
/app/*          /app.html       200
/out            https://example.com/docs  302
/out/*          https://example.com:8443/docs/:splat
/caf%C3%A9      /coffee
/tee            /thé
/wiki           https://en.wikipedia.org/wiki/Help:Contents
/shout          HTTPS://Example.com
/x/*            /y/:splat/
/loop/*         /loop/:splat
/shadowed       /first
/shadowed       /second
/               /landing        302
`
	rules, problems := redirects.Parse([]byte(file))
	if len(problems) != 0 {
		t.Fatalf("Parse reported %v, want no problems", problems)
	}
	tests := []struct {
		path string
		want redirects.Target
		ok   bool
	}{
		{"/old", redirects.Target{Location: "/new", Status: 301}, true},
		{"/old/", redirects.Target{Location: "/new", Status: 301}, true},
		{"/temp", redirects.Target{Location: "/elsewhere", Status: 302}, true},
		{"/home", redirects.Target{Location: "/", Status: 301}, true},
		{"/blog", redirects.Target{Location: "/news/", Status: 301}, true},
		{"/blog/2026/hello world", redirects.Target{Location: "/news/2026/hello%20world", Status: 301}, true},
		{"/u/a&b/posts/7", redirects.Target{Location: "/posts/7?by=a%26b", Status: 302}, true},
		{"/u/peter/posts", redirects.Target{}, false},
		{"/app/settings/keys", redirects.Target{Location: "/app.html", Status: 200}, true},
		{"/out", redirects.Target{Location: "https://example.com/docs", Status: 302}, true},
		{"/out/a/b", redirects.Target{Location: "https://example.com:8443/docs/a/b", Status: 301}, true},
		{"/café", redirects.Target{Location: "/coffee", Status: 301}, true},
		{"/tee", redirects.Target{Location: "/th%C3%A9", Status: 301}, true},
		{"/wiki", redirects.Target{Location: "https://en.wikipedia.org/wiki/Help:Contents", Status: 301}, true},
		{"/shout", redirects.Target{Location: "HTTPS://Example.com", Status: 301}, true},
		{"/x", redirects.Target{Location: "/y/", Status: 301}, true},
		{"/x/a", redirects.Target{Location: "/y/a/", Status: 301}, true},
		{"/loop/a", redirects.Target{}, false},
		{"/shadowed", redirects.Target{Location: "/first", Status: 301}, true},
		{"/", redirects.Target{Location: "/landing", Status: 302}, true},
		{"/Old", redirects.Target{}, false},
		{"/older", redirects.Target{}, false},
		{"/old/more", redirects.Target{}, false},
		{"old", redirects.Target{}, false},
	}
	for _, tt := range tests {
		got, ok := rules.Match(tt.path)
		if ok != tt.ok {
			t.Errorf("Match(%q) matched = %v, want %v (got %+v)", tt.path, ok, tt.ok, got)
			continue
		}
		if diff := cmp.Diff(tt.want, got); diff != "" {
			t.Errorf("Match(%q) (-want +got):\n%s", tt.path, diff)
		}
	}
}

func TestMatchKeepsATargetInTheSite(t *testing.T) {
	rules, problems := redirects.Parse([]byte("/go/* /:splat\n"))
	if len(problems) != 0 {
		t.Fatalf("Parse reported %v, want no problems", problems)
	}
	for _, path := range []string{"/go//example.com", "/go//example.com/x", `/go/\example.com`} {
		got, ok := rules.Match(path)
		if ok && (strings.HasPrefix(got.Location, "//") || strings.HasPrefix(got.Location, `/\`)) {
			t.Errorf("Match(%q) = %q, which a browser reads as another host", path, got.Location)
		}
	}
}

func TestParseProblems(t *testing.T) {
	tests := []struct {
		name string
		line string
		want string
	}{
		{"no target", "/old", "a rule needs a path and a target"},
		{"relative path", "old /new", "the path old does not start with /"},
		{"another host", "https://example.com/old /new", "a rule for another host is not supported"},
		{"forced", "/old /new 301!", "a forced rule (301!) is not supported"},
		{"status", "/old /new 307", "status 307 is not supported: use 301, 302 or 200"},
		{"status 404", "/* /404.html 404", "status 404 is not supported"},
		{"query parameter", "/store id=:id /blog/:id 301", "matching a query parameter (id=:id) is not supported"},
		{"condition", "/old /new 302 Country=no", "a condition (Country=no) is not supported"},
		{"condition without a status", "/old /new Country=no", "a condition (Country=no) is not supported"},
		{"text after the status", "/old /new 302 always", "the text after the status (always) is not understood"},
		{"dot segment", "/a/../b /c", "has a .. segment, which no request keeps"},
		{"splat in the middle", "/a/*/b /c", "has a * that is not at its end"},
		{"splat in a segment", "/a/b* /c", "has a * that is not a segment of its own"},
		{"query in the path", "/a?b=1 /c", "has a query or a fragment"},
		{"empty segment", "/a//b /c", "has an empty segment"},
		{"placeholder name", "/a/:1 /c", "must be a letter followed by letters, digits or _"},
		{"placeholder twice", "/:a/:a /c", "is used twice"},
		{"reserved placeholder", "/:splat /c", "the reserved :splat"},
		{"proxy", "/api/* https://api.example.com/:splat 200", "a rewrite (200) to another host is not supported"},
		{"host from a capture", "/go/:host https://:host/", "is not a valid URL"},
		{"credentials", "/go https://user@example.com/", "must name its host in full"},
		{"protocol-relative", "/go //example.com/", "must be a path that starts with one / or an http(s) URL"},
		{"backslash", `/go /\example.com/`, "must be a path that starts with one / or an http(s) URL"},
		{"other scheme", "/go javascript:alert(1)", "must be a path that starts with one / or an http(s) URL"},
		{"relative target", "/go there", "must be a path that starts with one / or an http(s) URL"},
		{"control character", "/go /a#\x00", "the line holds a control character"},
		{"bad escape", "/a%zz /b", "is not a valid URL path"},
		{"long line", "/a /" + strings.Repeat("b", 2000), "the line is longer than 2000 bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, problems := redirects.Parse([]byte("/ok /fine\n" + tt.line + "\n"))
			if rules.Len() != 1 {
				t.Errorf("Parse(%q) kept %d rules, want only the valid one", tt.line, rules.Len())
			}
			if len(problems) != 1 {
				t.Fatalf("Parse(%q) reported %v, want one problem", tt.line, problems)
			}
			got := problems[0].String()
			if !strings.HasPrefix(got, "_redirects line 2: ") || !strings.Contains(got, tt.want) || !strings.HasSuffix(got, ", so the rule is ignored") {
				t.Errorf("Parse(%q) problem = %q, want line 2, %q and that the rule is ignored", tt.line, got, tt.want)
			}
		})
	}
}

func TestParseSkipsAByteOrderMark(t *testing.T) {
	rules, problems := redirects.Parse([]byte("\ufeff/a /b\n"))
	if len(problems) != 0 || rules.Len() != 1 {
		t.Errorf("Parse kept %d rules with %v, want 1 and no problems", rules.Len(), problems)
	}
}

func TestSizeGrowsWithTheRules(t *testing.T) {
	small, _ := redirects.Parse([]byte("/a /b\n"))
	large, _ := redirects.Parse([]byte(strings.Repeat("/a/:b/:c/* /x/:b/:c/:splat?b=:b 302\n", redirects.MaxRules)))
	if small.Size() <= 0 || large.Size() < 500*small.Size() {
		t.Errorf("Size = %d for 1 rule and %d for %d longer ones, want it to grow with them", small.Size(), large.Size(), redirects.MaxRules)
	}
}

func TestParseKeepsAtMostMaxRules(t *testing.T) {
	var b strings.Builder
	for i := range redirects.MaxRules + 5 {
		fmt.Fprintf(&b, "/from-%d /to-%d\n", i, i)
	}
	rules, problems := redirects.Parse([]byte(b.String()))
	if rules.Len() != redirects.MaxRules {
		t.Errorf("Parse kept %d rules, want %d", rules.Len(), redirects.MaxRules)
	}
	if len(problems) != 1 || problems[0].Line != redirects.MaxRules+1 {
		t.Errorf("Parse reported %v, want one problem at line %d", problems, redirects.MaxRules+1)
	}
}

func TestParseReadsAnyLineEnding(t *testing.T) {
	rules, problems := redirects.Parse([]byte("/a /b\r\n\r\n\t/c\t/d  302  \r\n/e /f"))
	if len(problems) != 0 || rules.Len() != 3 {
		t.Errorf("Parse kept %d rules with %v, want 3 and no problems", rules.Len(), problems)
	}
}
