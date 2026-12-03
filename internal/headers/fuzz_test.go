package headers_test

import (
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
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

func FuzzLimitCache(f *testing.F) {
	for _, v := range []string{
		"public, max-age=86400, immutable", "max-age=99999999999;x", "max-age=99999999999 x", "x-max-age=9",
		"public; max-age=9", "max-age=400, stale-while-revalidate=100, stale-if-error=300", `max-age="900"`, "", ",,",
	} {
		f.Add(v, int64(600))
	}
	f.Fuzz(func(t *testing.T, value string, limit int64) {
		got := headers.LimitCache(value, limit)
		if again := headers.LimitCache(got, limit); again != got {
			t.Errorf("LimitCache(%q, %d) = %q, and of that %q", value, limit, got, again)
		}
		limit = max(limit, 0)
		var fresh, stale int64
		for part := range strings.SplitSeq(got, ", ") {
			name, arg, timed := strings.Cut(part, "=")
			if !timed {
				if got != "" && !regexp.MustCompile(`^[a-z-]+$`).MatchString(name) {
					t.Fatalf("LimitCache(%q, %d) = %q, which holds %q", value, limit, got, part)
				}
				continue
			}
			n, err := strconv.ParseInt(arg, 10, 64)
			if err != nil || n < 0 {
				t.Fatalf("LimitCache(%q, %d) = %q, which holds %q", value, limit, got, part)
			}
			switch name {
			case "max-age", "s-maxage":
				fresh = max(fresh, n)
			case "stale-while-revalidate", "stale-if-error":
				stale = max(stale, n)
			default:
				t.Fatalf("LimitCache(%q, %d) = %q, which gives %q a time", value, limit, got, name)
			}
		}
		if fresh+stale > limit {
			t.Errorf("LimitCache(%q, %d) = %q, which lets a cache use a response for %d seconds", value, limit, got, fresh+stale)
		}
	})
}
