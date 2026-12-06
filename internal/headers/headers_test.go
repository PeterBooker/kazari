package headers_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/headers"
)

func TestMatch(t *testing.T) {
	const file = `# fonts and data for other sites
/fonts/*
  Access-Control-Allow-Origin: *
  cache-control: Public,max-age=86400

/data/:name/latest.json
	Access-Control-Allow-Origin: https://app.example.com
	Access-Control-Expose-Headers: ETag

/*
  X-Robots-Tag: noarchive
  Link: </style.css>; rel=preload; as=style
/
  Link: </hero.avif>; rel=preload; as=image
/caf%C3%A9
  X-Robots-Tag: nosnippet
/empty
/flush
X-Robots-Tag: notranslate
    /deep/*
  Link: </deep.css>; rel=preload
`
	rules, problems := headers.Parse([]byte(file))
	if len(problems) != 0 {
		t.Fatalf("Parse reported %v, want no problems", problems)
	}
	if rules.Len() != 7 {
		t.Errorf("Parse kept %d paths, want 7: one sets no header", rules.Len())
	}
	all := []headers.Header{{Name: "X-Robots-Tag", Value: "noarchive"}, {Name: "Link", Value: "</style.css>; rel=preload; as=style"}}
	tests := []struct {
		path string
		want []headers.Header
	}{
		{"/fonts/inter.woff2", append([]headers.Header{
			{Name: "Access-Control-Allow-Origin", Value: "*"}, {Name: "Cache-Control", Value: "public, max-age=86400"}}, all...)},
		{"/fonts", append([]headers.Header{
			{Name: "Access-Control-Allow-Origin", Value: "*"}, {Name: "Cache-Control", Value: "public, max-age=86400"}}, all...)},
		{"/data/sales/latest.json", append([]headers.Header{
			{Name: "Access-Control-Allow-Origin", Value: "https://app.example.com"}, {Name: "Access-Control-Expose-Headers", Value: "ETag"}}, all...)},
		{"/data/sales/2026/latest.json", all},
		{"/", []headers.Header{{Name: "X-Robots-Tag", Value: "noarchive"},
			{Name: "Link", Value: "</style.css>; rel=preload; as=style, </hero.avif>; rel=preload; as=image"}}},
		{"/café", []headers.Header{{Name: "X-Robots-Tag", Value: "noarchive, nosnippet"}, all[1]}},
		{"/Fonts/inter.woff2", all},
		{"/empty", all},
		{"/flush", []headers.Header{{Name: "X-Robots-Tag", Value: "noarchive, notranslate"}, all[1]}},
		{"/deep/x", []headers.Header{all[0], {Name: "Link", Value: "</style.css>; rel=preload; as=style, </deep.css>; rel=preload"}}},
		{"fonts/inter.woff2", nil},
	}
	for _, tt := range tests {
		if diff := cmp.Diff(tt.want, rules.Match(tt.path)); diff != "" {
			t.Errorf("Match(%q) (-want +got):\n%s", tt.path, diff)
		}
	}
}

func TestParseProblems(t *testing.T) {
	tests := []struct {
		name string
		text string
		line int
		want string
	}{
		{"content security policy", "/*\n  Content-Security-Policy: default-src *", 2,
			"Content-Security-Policy cannot be set: the policy is the instance's: add sources with kazari.csp metadata, so the header is ignored"},
		{"cookie", "/*\n  set-cookie: a=b", 2, "Set-Cookie cannot be set: a page host sets no cookie for a page"},
		{"location", "/*\n  Location: /x", 2, "Location cannot be set: a file's headers do not redirect"},
		{"credentials", "/*\n  Access-Control-Allow-Credentials: true", 2, "Access-Control-Allow-Credentials cannot be set"},
		{"preflight", "/*\n  Access-Control-Allow-Methods: GET, POST", 2, "no preflight request succeeds"},
		{"another header", "/*\n  X-Frame-Options: DENY", 2,
			"X-Frame-Options cannot be set: a file sets only Cache-Control, Link, X-Robots-Tag, Access-Control-Allow-Origin, Access-Control-Expose-Headers"},
		{"worker scope", "/*\n  Service-Worker-Allowed: /", 2, "Service-Worker-Allowed cannot be set: a file sets only"},
		{"removal", "/*\n  ! Link", 2, "removing a header (! Link) is not supported"},
		{"no value", "/*\n  Link:", 2, `"Link:" is not a header: write Name: value`},
		{"no colon", "/*\n  Link", 2, `"Link" is neither a header (Name: value) nor a path, which starts with /`},
		{"value outside ASCII", "/*\n  Link: </é>; rel=preload", 2, "the value of Link holds a character outside printable ASCII"},
		{"control character", "/*\n  Link: </a>\x00", 2, "the line holds a control character, so the header is ignored"},
		{"control character in a path", "/a\x00\n  Link: </a>", 1, "the line holds a control character, so the headers below it are ignored"},
		{"relative path", "fonts/*\n  Link: </a>", 1, `"fonts/*" is neither a header (Name: value) nor a path, which starts with /, so the headers below it are ignored`},
		{"placeholder with more", "/:page.html\n  Link: </a>", 1, "the placeholder :page.html must be a whole segment"},
		{"splat in a value", "/files/*\n  Link: </:splat>; rel=canonical", 2, "the value of Link uses :splat, which is not filled in, so the header is ignored"},
		{"placeholder in a value", "/u/:name\n  Link: </people/:name>; rel=canonical", 2, "the value of Link uses :name, which is not filled in"},
		{"unknown directive", "/*\n  Cache-Control: max-age=60;x", 2, `Cache-Control holds "max-age=60;x", which is not a directive a file can set`},
		{"directive of another header", "/*\n  Cache-Control: public, x-max-age=60", 2, `Cache-Control holds "x-max-age=60"`},
		{"lifetime that is no number", "/*\n  Cache-Control: max-age=soon", 2, `Cache-Control holds "max-age=soon"`},
		{"another host", "https://example.com/*\n  Link: </a>", 1, "a path on another host is not supported"},
		{"splat in the middle", "/a/*/b\n  Link: </a>", 1, "has a * that is not at its end"},
		{"splat in a segment", "/a/*.css\n  Link: </a>", 1, "has a * that is not a segment of its own"},
		{"query", "/a?b=1\n  Link: </a>", 1, "has a space, a query or a fragment"},
		{"bad escape", "/a%zz\n  Link: </a>", 1, "is not a valid URL path"},
		{"long line", "/*\n  Link: <" + strings.Repeat("a", 2000) + ">", 2, "the line is longer than 2000 bytes, so the header is ignored"},
		{"long path", "/" + strings.Repeat("a", 2000) + "\n  Link: </a>", 1, "the line is longer than 2000 bytes, so the headers below it are ignored"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, problems := headers.Parse([]byte("/ok\n  X-Robots-Tag: noarchive\n" + tt.text + "\n"))
			if got := rules.Match("/ok"); len(got) != 1 {
				t.Errorf("Match(/ok) = %v, want the header of the valid rule alone", got)
			}
			if len(problems) != 1 {
				t.Fatalf("Parse(%q) reported %v, want one problem", tt.text, problems)
			}
			got := problems[0].String()
			if !strings.HasPrefix(got, fmt.Sprintf("_headers line %d: ", tt.line+2)) || !strings.Contains(got, tt.want) {
				t.Errorf("Parse(%q) problem = %q, want line %d and %q", tt.text, got, tt.line+2, tt.want)
			}
		})
	}
}

// Headers below a refused line must not reach the path above, which may be wider.
func TestParseIgnoresHeadersOfARefusedPath(t *testing.T) {
	for _, refused := range []string{
		"fonts/*", "  /a/*/b", "/" + strings.Repeat("a", 2000), "/a\x00", "https://example.com/*", "/:page.html", "/a?b",
	} {
		file := "/*\n  X-Robots-Tag: noarchive\n" + refused + "\n  Access-Control-Allow-Origin: *\n/a\n  Link: </b>; rel=prev\n"
		rules, problems := headers.Parse([]byte(file))
		if len(problems) != 1 || problems[0].Line != 3 {
			t.Errorf("Parse with the line %q reported %v, want one problem at line 3", refused, problems)
		}
		want := []headers.Header{{Name: "X-Robots-Tag", Value: "noarchive"}}
		if diff := cmp.Diff(want, rules.Match("/secret.json")); diff != "" {
			t.Errorf("Match(/secret.json) below the refused line %q (-want +got):\n%s", refused, diff)
		}
		if got := rules.Match("/a"); len(got) != 2 {
			t.Errorf("Match(/a) = %v, want the two headers of the paths that were read", got)
		}
	}
}

func TestParseReportsAHeaderAboveEveryPath(t *testing.T) {
	rules, problems := headers.Parse([]byte("\ufeffLink: </a>; rel=next\n/*\n  Link: </b>; rel=prev\n"))
	if len(problems) != 1 || !strings.Contains(problems[0].String(), "_headers line 1: Link comes before the first path, so the header is ignored") {
		t.Errorf("Parse reported %v, want the first line as a header before every path", problems)
	}
	if got := rules.Match("/"); len(got) != 1 || got[0].Value != "</b>; rel=prev" {
		t.Errorf("Match(/) = %v, want the header below the path alone", got)
	}
}

func TestRevalidate(t *testing.T) {
	tests := []struct {
		value, want string
	}{
		{"", "no-cache"},
		{"public, max-age=600", "public, no-cache"},
		{"public, max-age=31536000, immutable", "public, no-cache"},
		{"s-maxage=60, stale-while-revalidate=30, stale-if-error=60", "no-cache"},
		{"private, max-age=60", "private, no-cache"},
		{"no-store", "no-store, no-cache"},
		{"no-cache, must-revalidate", "must-revalidate, no-cache"},
		{"max-age=60, community=\"x\"", "no-cache"},
	}
	for _, tt := range tests {
		if got := headers.Revalidate(tt.value); got != tt.want {
			t.Errorf("Revalidate(%q) = %q, want %q", tt.value, got, tt.want)
		}
	}
}

func TestLimitCache(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"no lifetime", "no-cache", "no-cache"},
		{"within the limit", "public, max-age=60", "public, max-age=60"},
		{"past the limit", "public, max-age=3600, immutable", "public, max-age=600, immutable"},
		{"both lifetimes", "MAX-AGE=3600 ,s-maxage=7200", "max-age=600, s-maxage=600"},
		{"too long to count", "max-age=99999999999999999999999", "max-age=600"},
		{"stale time within what is left", "max-age=400, stale-while-revalidate=100, stale-if-error=300", "max-age=400, stale-while-revalidate=100, stale-if-error=200"},
		{"stale time with nothing left", "max-age=600, stale-while-revalidate=600", "max-age=600, stale-while-revalidate=0"},
		{"stale time ahead of the lifetime", "stale-if-error=600, s-maxage=500", "stale-if-error=100, s-maxage=500"},
		{"stale time alone", "stale-while-revalidate=900", "stale-while-revalidate=600"},
		{"parameter after the number", "max-age=99999999999;x, public", "public"},
		{"space after the number", "max-age=99999999999 x", ""},
		{"another directive's name", "x-max-age=99999999999, private", "private"},
		{"semicolons", "public; max-age=99999999999", ""},
		{"quoted number", `max-age="900"`, ""},
		{"negative", "max-age=-1, no-store", "no-store"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := headers.LimitCache(tt.value, 600); got != tt.want {
				t.Errorf("LimitCache(%q, 600) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestParseKeepsAtMostMaxRules(t *testing.T) {
	var b strings.Builder
	for i := range headers.MaxRules + 3 {
		fmt.Fprintf(&b, "/p%d\n  Link: </a>; rel=next\n", i)
	}
	rules, problems := headers.Parse([]byte(b.String()))
	if rules.Len() != headers.MaxRules {
		t.Errorf("Parse kept %d paths, want %d", rules.Len(), headers.MaxRules)
	}
	if len(problems) != 1 || problems[0].Line != 2*headers.MaxRules+1 {
		t.Errorf("Parse reported %v, want one problem at line %d", problems, 2*headers.MaxRules+1)
	}
}
