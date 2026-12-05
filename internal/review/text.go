package review

import (
	"bytes"
	"iter"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var unread = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Template: true, atom.Noscript: true, atom.Title: true,
	atom.Iframe: true, atom.Noembed: true, atom.Noframes: true,
}

// inline elements do not break a word; every other tag ends one.
var inline = map[atom.Atom]bool{
	atom.A: true, atom.Abbr: true, atom.B: true, atom.Bdi: true, atom.Bdo: true, atom.Cite: true, atom.Code: true,
	atom.Data: true, atom.Del: true, atom.Dfn: true, atom.Em: true, atom.Font: true, atom.I: true, atom.Img: true,
	atom.Ins: true, atom.Kbd: true, atom.Label: true, atom.Mark: true, atom.Q: true, atom.S: true, atom.Samp: true,
	atom.Small: true, atom.Span: true, atom.Strong: true, atom.Sub: true, atom.Sup: true, atom.Time: true, atom.U: true,
	atom.Var: true, atom.Wbr: true,
}

// Text reads the stored bytes alone, so text a script writes into the page is not in it.
func Text(src []byte) string {
	z := html.NewTokenizer(bytes.NewReader(src))
	var (
		b    strings.Builder
		skip int
	)
	for {
		switch z.Next() {
		case html.ErrorToken:
			return collapse(b.String())
		case html.TextToken:
			if skip == 0 {
				b.Write(z.Text())
			}
		case html.StartTagToken:
			name, _ := z.TagName()
			a := atom.Lookup(name)
			switch {
			case unread[a]:
				skip++
			case !inline[a]:
				b.WriteByte(' ')
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			a := atom.Lookup(name)
			switch {
			case unread[a]:
				skip = max(skip-1, 0)
			case !inline[a]:
				b.WriteByte(' ')
			}
		case html.SelfClosingTagToken:
			name, _ := z.TagName()
			if !inline[atom.Lookup(name)] {
				b.WriteByte(' ')
			}
		}
	}
}

// A quote is compared without spaces: a browser's selection may put a line
// break between two blocks where the stored text has nothing.
func squeeze(s string) string { return strings.ReplaceAll(s, " ", "") }

// span is offsets into the text before squeezing.
type span struct{ start, end int }

// spans yields places in order without overlaps, reading text once and only
// as far as the caller asks.
func spans(text, exact string) iter.Seq[span] { return countedSpans(text, exact, nil) }

func countedSpans(text, exact string, steps *int) iter.Seq[span] {
	return func(yield func(span) bool) {
		sq, want := squeeze(text), squeeze(collapse(exact))
		if want == "" {
			return
		}
		// skipped counts the non-space bytes before pos: its squeezed offset.
		pos, skipped := 0, 0
		for from := 0; ; {
			i := strings.Index(sq[from:], want)
			if i < 0 {
				return
			}
			i += from
			start := pos
			for ; start < len(text); start++ {
				if steps != nil {
					*steps++
				}
				if text[start] != ' ' {
					if skipped == i {
						break
					}
					skipped++
				}
			}
			end, rest := start+1, len(want)-1
			skipped += len(want)
			for ; rest > 0; end++ {
				if steps != nil {
					*steps++
				}
				if text[end] != ' ' {
					rest--
				}
			}
			if !yield(span{start, end}) {
				return
			}
			pos, from = end, i+len(want)
		}
	}
}

func quoteAt(text string, s span) Quote {
	return Quote{
		Exact:  text[s.start:s.end],
		Prefix: lastRunes(strings.TrimSpace(text[:s.start]), QuoteContext),
		Suffix: firstRunes(strings.TrimSpace(text[s.end:]), QuoteContext),
	}
}

// Locate ignores white space.
func Locate(text, exact string) (Quote, bool) {
	for s := range spans(text, exact) {
		return quoteAt(text, s), true
	}
	return Quote{}, false
}
