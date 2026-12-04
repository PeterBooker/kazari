package review_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/review"
)

// The text of a document is collapsed, whatever the document: no white
// space at either end, none but single spaces inside, and extracting it
// never panics.
func FuzzText(f *testing.F) {
	for _, seed := range []string{
		"", "plain", "<p>one</p><p>two</p>", "<script>var a = '</p>'</script>x", "<template><b>x</template>",
		"<p>a&nbsp;b c</p>", "<title>t</title><style>s", "</script></template>x", "<svg><text>1</text></svg>",
		"<!-- c --><!doctype html><P>X</P>", "<a\x00b>", "\xff\xfe<p>\xff</p>",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		text := review.Text([]byte(src))
		if text != strings.Join(strings.Fields(text), " ") {
			t.Errorf("Text(%q) = %q, which is not collapsed", src, text)
		}
		if again := review.Text([]byte(src)); again != text {
			t.Errorf("Text(%q) gave %q and then %q", src, text, again)
		}
	})
}

// A quote that Locate finds is in the text, spaces aside, with the text
// either side of it; every run of words of the text is found.
func FuzzLocate(f *testing.F) {
	f.Add("Plans Team Team plan, billed yearly per seat.", "billed yearly", 6, 9)
	f.Add("a b a b", "a  b", 0, 3)
	f.Add("naïve café", "ve ca", 2, 5)
	f.Add("", "x", 0, 0)
	f.Add("x", "", 0, 1)
	f.Fuzz(func(t *testing.T, text, exact string, from, to int) {
		if !utf8.ValidString(text) || !utf8.ValidString(exact) {
			t.Skip()
		}
		text = strings.Join(strings.Fields(text), " ")
		squeeze := func(s string) string { return strings.Join(strings.Fields(s), "") }

		if q, ok := review.Locate(text, exact); ok {
			if squeeze(q.Exact) != squeeze(exact) {
				t.Errorf("Locate(%q, %q) found %q, which is not the quote", text, exact, q.Exact)
			}
			at := strings.Index(text, q.Exact)
			if at < 0 {
				t.Fatalf("Locate(%q, %q) found %q, which the text does not hold", text, exact, q.Exact)
			}
			if !strings.HasSuffix(strings.TrimSpace(text[:at]), q.Prefix) || !strings.HasPrefix(strings.TrimSpace(text[at+len(q.Exact):]), q.Suffix) {
				t.Errorf("Locate(%q, %q) = %+v, whose context is not beside the quote", text, exact, q)
			}
			if n := utf8.RuneCountInString(q.Prefix); n > review.QuoteContext {
				t.Errorf("Locate(%q, %q) kept a prefix of %d characters", text, exact, n)
			}
		} else if squeeze(exact) != "" && strings.Contains(squeeze(text), squeeze(exact)) {
			t.Errorf("Locate(%q, %q) found nothing, and the text holds the quote", text, exact)
		}

		if from < 0 || to > len(text) || from >= to || !utf8.ValidString(text[from:to]) || squeeze(text[from:to]) == "" {
			return
		}
		if _, ok := review.Locate(text, text[from:to]); !ok {
			t.Errorf("Locate(%q, %q) did not find a piece of the text", text, text[from:to])
		}
	})
}
