package review

import (
	"bytes"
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

// unsqueezed returns the offset in text of the byte that squeeze(text)
// holds at n, and len(text) for the end.
func unsqueezed(text string, n int) int {
	for i := 0; i < len(text); i++ {
		if text[i] == ' ' {
			continue
		}
		if n == 0 {
			return i
		}
		n--
	}
	return len(text)
}

// span is where squeezed text holds a quote, as offsets into the text it
// was squeezed from.
type span struct{ start, end int }

// spans returns every place collapsed text holds exact, white space aside,
// in order and without overlaps.
func spans(text, exact string) []span {
	sq, want := squeeze(text), squeeze(collapse(exact))
	if want == "" {
		return nil
	}
	var out []span
	for from := 0; ; {
		i := strings.Index(sq[from:], want)
		if i < 0 {
			return out
		}
		i += from
		start := unsqueezed(text, i)
		end := unsqueezed(text[start:], len(want)-1) + start + 1
		out = append(out, span{start, end})
		from = i + len(want)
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
	found := spans(text, exact)
	if len(found) == 0 {
		return Quote{}, false
	}
	return quoteAt(text, found[0]), true
}
