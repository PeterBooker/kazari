package review

import (
	"bytes"
	"iter"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// unread are the elements whose content is no text of the page.
var unread = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Template: true, atom.Noscript: true, atom.Title: true,
	atom.Iframe: true, atom.Noembed: true, atom.Noframes: true,
}

// inline are the elements that do not break the text around them: every
// other tag ends a word.
var inline = map[atom.Atom]bool{
	atom.A: true, atom.Abbr: true, atom.B: true, atom.Bdi: true, atom.Bdo: true, atom.Cite: true, atom.Code: true,
	atom.Data: true, atom.Del: true, atom.Dfn: true, atom.Em: true, atom.Font: true, atom.I: true, atom.Img: true,
	atom.Ins: true, atom.Kbd: true, atom.Label: true, atom.Mark: true, atom.Q: true, atom.S: true, atom.Samp: true,
	atom.Small: true, atom.Span: true, atom.Strong: true, atom.Sub: true, atom.Sup: true, atom.Time: true, atom.U: true,
	atom.Var: true, atom.Wbr: true,
}

// Text returns the text of an HTML document as a reader meets it: what is
// between the tags, without scripts, styles and templates, each run of
// white space one space. It reads the stored bytes alone, so text a script
// writes into the page is not in it.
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

// squeeze drops the spaces of collapsed text. A quote is compared without
// them: where a browser's selection puts a line break between two blocks,
// the stored text may have nothing.
func squeeze(s string) string { return strings.ReplaceAll(s, " ", "") }

// span is where squeezed text holds a quote, as offsets into the text it
// was squeezed from.
type span struct{ start, end int }

// spans yields every place collapsed text holds exact, white space aside,
// in order and without overlaps. It reads text once from front to back, and
// only as far as the caller asks for places.
func spans(text, exact string) iter.Seq[span] { return countedSpans(text, exact, nil) }

// countedSpans is spans that adds the bytes of text it looks at to steps,
// when that is not nil.
func countedSpans(text, exact string, steps *int) iter.Seq[span] {
	return func(yield func(span) bool) {
		sq, want := squeeze(text), squeeze(collapse(exact))
		if want == "" {
			return
		}
		// pos is a byte of text and skipped the characters before it that
		// are not spaces: the squeezed offset pos stands at.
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

// quoteAt returns the words of text at s with the text either side.
func quoteAt(text string, s span) Quote {
	return Quote{
		Exact:  text[s.start:s.end],
		Prefix: lastRunes(strings.TrimSpace(text[:s.start]), QuoteContext),
		Suffix: firstRunes(strings.TrimSpace(text[s.end:]), QuoteContext),
	}
}

// Locate returns the first place collapsed text holds exact, with the text
// either side, and false when it holds it nowhere. White space is not
// compared.
func Locate(text, exact string) (Quote, bool) {
	for s := range spans(text, exact) {
		return quoteAt(text, s), true
	}
	return Quote{}, false
}
