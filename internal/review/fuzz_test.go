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

// A file read for its text and its elements never panics, whatever it
// holds, and its text is the text Text reads.
func FuzzParseDocument(f *testing.F) {
	for _, seed := range []string{
		"", "<p>one<p>two</div></p>", "</p></body>", "<ul><li>a<li>b</ul>", "<b><i>x</b></i>", `<p id="a" id="b">x</p>`,
		"<img id=chart><br/><input>", "<script><p id=x></script><template><p></template>", "<P ID=Team>Team</P>", "\xff<a\x00 id=\xfe>",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		doc := review.ParseDocument([]byte(src))
		if !doc.Readable || doc.Text != review.Text([]byte(src)) {
			t.Errorf("ParseDocument(%q): readable %v, text %q; want the text Text reads", src, doc.Readable, doc.Text)
		}
	})
}

// Where a version leaves a quote: bound words are the quote, spaces aside,
// moved words are in the page, the state is one of the four, and the same
// question has the same answer.
func FuzzPlace(f *testing.F) {
	f.Add("<p>Team plan, billed yearly per seat.</p>", "billed yearly per seat", "Team plan,", ".", "")
	f.Add("<p>Team plan, billed yearly per active seat.</p>", "billed yearly per seat", "Team plan,", ".", "bound")
	f.Add("<td>Seats</td><td>100</td>", "10", "Seats", "", "")
	f.Add("<p>nothing alike</p>", "Loaded from the API", "", "", "unknown")
	f.Add("", "x", "", "", "")
	f.Add("<p>aaa aaa aaa aaa</p>", "aaa  aaa", "aaa", "aaa", "moved")
	f.Fuzz(func(t *testing.T, src, exact, prefix, suffix, before string) {
		if !utf8.ValidString(exact) || !utf8.ValidString(prefix) || !utf8.ValidString(suffix) {
			t.Skip()
		}
		squeeze := func(s string) string { return strings.Join(strings.Fields(s), "") }
		doc := review.ParseDocument([]byte(src))
		anchor := review.Anchor{Kind: review.AnchorText, Quote: &review.Quote{Exact: exact, Prefix: prefix, Suffix: suffix}}
		state, found := review.Place(doc, anchor, before)
		switch state {
		case review.Bound:
			if squeeze(found.Quote.Exact) != squeeze(exact) || squeeze(exact) == "" {
				t.Errorf("Place(%q, %q) is bound to %q, which is not the quote", src, exact, found.Quote.Exact)
			}
		case review.Moved:
			if !strings.Contains(doc.Text, found.Quote.Exact) || found.Quote.Exact == "" {
				t.Errorf("Place(%q, %q) moved to %q, which the page does not hold", src, exact, found.Quote.Exact)
			}
			if before == review.Unknown {
				t.Errorf("Place(%q, %q) moved words the file never held", src, exact)
			}
		case review.Gone, review.Unknown:
			if *found.Quote != *anchor.Quote {
				t.Errorf("Place(%q, %q) = %s and changed the quote to %+v", src, exact, state, found.Quote)
			}
		default:
			t.Errorf("Place(%q, %q) = %q, which is no state", src, exact, state)
		}
		if state != review.Bound && state != review.Moved && squeeze(exact) != "" && strings.Contains(doc.Text, strings.Join(strings.Fields(exact), " ")) &&
			prefix == "" && suffix == "" {
			t.Errorf("Place(%q, %q) = %s, and the page holds the quote", src, exact, state)
		}
		if again, _ := review.Place(doc, anchor, before); again != state {
			t.Errorf("Place(%q, %q) = %s and then %s", src, exact, state, again)
		}
		for _, q := range []string{found.Quote.Prefix, found.Quote.Suffix} {
			if n := utf8.RuneCountInString(q); state != review.Gone && state != review.Unknown && n > review.QuoteContext {
				t.Errorf("Place(%q, %q) kept %d characters of context", src, exact, n)
			}
		}
	})
}
