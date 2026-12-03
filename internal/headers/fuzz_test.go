package headers_test

import (
	"net/textproto"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/headers"
)

func FuzzParse(f *testing.F) {
	for _, file := range []string{
		"/fonts/*\n  Access-Control-Allow-Origin: *\n  cache-control: public, max-age=86400\n",
		"/*\n\tX-Robots-Tag: noarchive\n/\n  Link: </a>; rel=preload\n/:a/b\n  Link: </b>; rel=next\n",
		"/*\n  Set-Cookie: a=b\n  ! Link\n  Location: /\nCache-Control: no-store\n",
		"", "\r\n\t#\n", "/\n  :\n",
	} {
		f.Add(file, "/fonts/inter.woff2")
		f.Add(file, "/")
	}
	f.Fuzz(func(t *testing.T, file, path string) {
		rules, problems := headers.Parse([]byte(file))
		if rules.Len() > headers.MaxRules {
			t.Errorf("Parse kept %d paths, want at most %d", rules.Len(), headers.MaxRules)
		}
		lines := strings.Count(file, "\n") + 1
		for _, p := range problems {
			if p.Line < 1 || p.Line > lines || p.Message == "" {
				t.Errorf("Parse(%q) reported %+v in %d lines", file, p, lines)
			}
		}
		got := rules.Match(path)
		again, _ := headers.Parse([]byte(file))
		if diff := cmp.Diff(got, again.Match(path)); diff != "" {
			t.Errorf("Match(%q) differs between two parses of %q (-first +second):\n%s", path, file, diff)
		}
		seen := map[string]bool{}
		for _, h := range got {
			if !slices.Contains(headers.Allowed, h.Name) || h.Name != textproto.CanonicalMIMEHeaderKey(h.Name) {
				t.Errorf("Match(%q) sets %q with the file %q, want only %v", path, h.Name, file, headers.Allowed)
			}
			if seen[h.Name] {
				t.Errorf("Match(%q) lists %s twice", path, h.Name)
			}
			seen[h.Name] = true
			if h.Value == "" {
				t.Errorf("Match(%q) sets %s to nothing", path, h.Name)
			}
			for i := 0; i < len(h.Value); i++ {
				if c := h.Value[i]; c < 0x20 || c > 0x7e {
					t.Fatalf("Match(%q) sets %s to %q, which holds the byte %#x", path, h.Name, h.Value, c)
				}
			}
		}
	})
}
