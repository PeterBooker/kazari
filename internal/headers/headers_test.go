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
  cache-control: public, max-age=86400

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
`
	rules, problems := headers.Parse([]byte(file))
	if len(problems) != 0 {
		t.Fatalf("Parse reported %v, want no problems", problems)
	}
	if rules.Len() != 5 {
		t.Errorf("Parse kept %d paths, want 5: one sets no header", rules.Len())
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
		{"location", "/*\n  Location: /x", 2, "Location cannot be set: redirects belong in _redirects"},
		{"credentials", "/*\n  Access-Control-Allow-Credentials: true", 2, "Access-Control-Allow-Credentials cannot be set"},
		{"preflight", "/*\n  Access-Control-Allow-Methods: GET, POST", 2, "no preflight request succeeds"},
		{"another header", "/*\n  X-Frame-Options: DENY", 2,
			"X-Frame-Options cannot be set: a file sets only Cache-Control, Link, X-Robots-Tag, Access-Control-Allow-Origin, Access-Control-Expose-Headers"},
		{"removal", "/*\n  ! Link", 2, "removing a header (! Link) is not supported"},
		{"no value", "/*\n  Link:", 2, `"Link:" is not a header: write Name: value`},
		{"no colon", "/*\n  Link", 2, `"Link" is not a header: write Name: value`},
		{"value outside ASCII", "/*\n  Link: </é>; rel=preload", 2, "the value of Link holds a character outside printable ASCII"},
		{"control character", "/*\n  Link: </a>\x00", 2, "holds a control character"},
		{"header that is not indented", "/*\nCache-Control: no-store", 2,
			`"Cache-Control: no-store" is not indented, so it reads as a path, and a path starts with /, so the headers below it are ignored`},
		{"relative path", "fonts/*\n  Link: </a>", 1, "the path fonts/* does not start with /"},
		{"another host", "https://example.com/*\n  Link: </a>", 1, "a path on another host is not supported"},
		{"splat in the middle", "/a/*/b\n  Link: </a>", 1, "has a * that is not at its end"},
		{"splat in a segment", "/a/*.css\n  Link: </a>", 1, "has a * that is not a segment of its own"},
		{"query", "/a?b=1\n  Link: </a>", 1, "has a space, a query or a fragment"},
		{"bad escape", "/a%zz\n  Link: </a>", 1, "is not a valid URL path"},
		{"long line", "/*\n  Link: <" + strings.Repeat("a", 2000) + ">", 2, "the line is longer than 2000 bytes"},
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

func TestParseIgnoresHeadersOfARefusedPath(t *testing.T) {
	rules, problems := headers.Parse([]byte("fonts/*\n  Access-Control-Allow-Origin: *\n/a\n  Link: </b>; rel=prev\n"))
	if len(problems) != 1 {
		t.Errorf("Parse reported %v, want one problem for the path", problems)
	}
	if got := rules.Match("/fonts/x"); got != nil {
		t.Errorf("Match(/fonts/x) = %v, want none: its path was refused", got)
	}
	if got := rules.Match("/a"); len(got) != 1 {
		t.Errorf("Match(/a) = %v, want one header", got)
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
