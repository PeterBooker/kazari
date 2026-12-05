package review

import (
	"bytes"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// MoveFloor is the least trigram similarity at which changed text still counts
// as the thread's words; a weaker match lands on the wrong text, in a table of
// repeated cells before anywhere.
const MoveFloor = 0.6

const (
	// A shorter quote is like too much to look for by likeness alone.
	minFuzzyQuote = 8
	// maxFuzzyText is in characters; a longer page keeps threads whose words are
	// missing as they are.
	maxFuzzyText     = 1 << 20
	elementTextBytes = MaxElementText * utf8.UTFMax
	// maxDocDepth (open elements), maxDocElements and maxDocKept (bytes of
	// element text) bound parsing; a file past one is read as no page of text.
	maxDocDepth    = 1024
	maxDocElements = 1 << 18
	maxDocKept     = 32 << 20
)

var void = map[atom.Atom]bool{
	atom.Area: true, atom.Base: true, atom.Br: true, atom.Col: true, atom.Embed: true, atom.Hr: true, atom.Img: true,
	atom.Input: true, atom.Link: true, atom.Meta: true, atom.Source: true, atom.Track: true, atom.Wbr: true,
}

// Document is read once to place the threads of its path.
type Document struct {
	// Readable is false for a file that is no page of text, whose threads no
	// version can be compared on.
	Text     string
	Readable bool
	elements []docElement
}

type docElement struct {
	tag, id string
	// own is the element's direct text, all includes its descendants; both cut
	// at elementTextBytes.
	own, all string
}

func ParseDocument(src []byte) *Document {
	d := &Document{Text: Text(src), Readable: true}
	type open struct {
		el       docElement
		own, all strings.Builder
	}
	var (
		stack []*open
		kept  int
		// full counts elements from the stack bottom that hold all their text;
		// an element holds all its descendants do, so those come first.
		full int
	)
	keep := func(b *strings.Builder, text []byte) bool {
		text = text[:min(len(text), elementTextBytes-b.Len())]
		if kept += len(text); kept > maxDocKept {
			return false
		}
		b.Write(text)
		return true
	}
	closeTop := func() {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		full = min(full, len(stack))
		top.el.own, top.el.all = collapse(top.own.String()), collapse(top.all.String())
		d.elements = append(d.elements, top.el)
	}
	z := html.NewTokenizer(bytes.NewReader(src))
	skip := 0
	for {
		switch z.Next() {
		case html.ErrorToken:
			for len(stack) > 0 {
				closeTop()
			}
			return d
		case html.TextToken:
			if skip > 0 || len(stack) == 0 {
				continue
			}
			text := z.Text()
			if top := stack[len(stack)-1]; top.own.Len() < elementTextBytes && !keep(&top.own, text) {
				return &Document{}
			}
			for _, o := range stack[full:] {
				if o.all.Len() < elementTextBytes && !keep(&o.all, text) {
					return &Document{}
				}
			}
			for full < len(stack) && stack[full].all.Len() >= elementTextBytes {
				full++
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			el := docElement{tag: string(name)}
			for hasAttr {
				var key, val []byte
				key, val, hasAttr = z.TagAttr()
				if string(key) == "id" && el.id == "" {
					el.id = string(val)
				}
			}
			a := atom.Lookup(name)
			if unread[a] {
				skip++
				continue
			}
			if len(d.elements)+len(stack) >= maxDocElements {
				return &Document{}
			}
			if void[a] {
				d.elements = append(d.elements, el)
				continue
			}
			if len(stack) >= maxDocDepth {
				return &Document{}
			}
			stack = append(stack, &open{el: el})
		case html.EndTagToken:
			name, _ := z.TagName()
			if unread[atom.Lookup(name)] {
				skip = max(skip-1, 0)
				continue
			}
			// Closes the nearest element of that name and those left open inside it.
			for i, s := range slices.Backward(stack) {
				if s.el.tag != string(name) {
					continue
				}
				for len(stack) > i {
					closeTop()
				}
				break
			}
		}
	}
}

func TextDocument(src []byte) *Document {
	return &Document{Text: collapse(string(src)), Readable: true}
}

// has matches by tag and id, else by tag and a text prefix.
func (d *Document) has(want *Element) bool {
	if want == nil || want.Tag == "" {
		return false
	}
	if want.ID != "" {
		for _, e := range d.elements {
			if e.tag == want.Tag && e.id == want.ID {
				return true
			}
		}
	}
	if want.Text == "" {
		return false
	}
	for _, e := range d.elements {
		if e.tag != want.Tag {
			continue
		}
		text := e.own
		if text == "" {
			text = e.all
		}
		if strings.HasPrefix(text, want.Text) {
			return true
		}
	}
	return false
}

// Place says where a version leaves an anchor; d is nil when the version has
// no file at its path, before is the previous state. The anchor returned is
// the one to look for next time.
func Place(d *Document, a Anchor, before string) (state string, found Anchor) {
	if d == nil {
		return Gone, a
	}
	switch a.Kind {
	case AnchorPage:
		return Bound, a
	case AnchorElement, AnchorPoint:
		switch {
		case !d.Readable:
			return Unknown, a
		case d.has(a.Element):
			return Bound, a
		// An element the stored file never held is drawn by a script.
		case before == Unknown:
			return Unknown, a
		}
		return Gone, a
	case AnchorText:
		if a.Quote == nil || !d.Readable {
			return Unknown, a
		}
		if q, ok := exact(d.Text, *a.Quote); ok {
			a.Quote = &q
			return Bound, a
		}
		// Words the stored file never held are written by a script, and
		// no stored file says what became of them.
		if before == Unknown {
			return Unknown, a
		}
		if utf8.RuneCountInString(d.Text) > maxFuzzyText {
			return Unknown, a
		}
		if q, ok := nearest(d.Text, *a.Quote); ok {
			a.Quote = &q
			return Moved, a
		}
		return Gone, a
	}
	return Unknown, a
}

// exact prefers the occurrence its prefix and suffix point at, else the first.
// Words inside longer ones ("10" in "100") count only with both prefix and
// suffix beside them.
func exact(text string, q Quote) (Quote, bool) {
	best, bestScore := span{}, -1
	before, after := squeeze(q.Prefix), squeeze(q.Suffix)
	// Context is at most QuoteContext characters, with as many spaces.
	const reach = 2 * QuoteContext * utf8.UTFMax
	for s := range spans(text, q.Exact) {
		score := 0
		if before != "" && strings.HasSuffix(squeeze(text[max(0, s.start-reach):s.start]), before) {
			score += 2
		}
		if after != "" && strings.HasPrefix(squeeze(text[s.end:min(len(text), s.end+reach)]), after) {
			score += 2
		}
		if !wholeWords(text, s) && score < 4 && before+after != "" {
			continue
		}
		if score > bestScore {
			best, bestScore = s, score
		}
		if score == 4 {
			break
		}
	}
	if bestScore < 0 {
		return Quote{}, false
	}
	return quoteAt(text, best), true
}

func wholeWords(text string, s span) bool {
	inner, _ := utf8.DecodeRuneInString(text[s.start:])
	outer, _ := utf8.DecodeLastRuneInString(text[:s.start])
	if s.start > 0 && wordRune(inner) && wordRune(outer) {
		return false
	}
	inner, _ = utf8.DecodeLastRuneInString(text[:s.end])
	outer, _ = utf8.DecodeRuneInString(text[s.end:])
	return s.end == len(text) || !wordRune(inner) || !wordRune(outer)
}

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func nearest(text string, q Quote) (Quote, bool) {
	want := fold(q.Exact)
	best, bestScore := span{}, 0.0
	consider := func(s span) {
		if s.end <= s.start {
			return
		}
		if score := similarity(want, fold(text[s.start:s.end])); score > bestScore {
			best, bestScore = s, score
		}
	}
	// Preferred over likeness alone, which may find a shorter stretch.
	if s, ok := between(text, q); ok {
		if consider(s); bestScore >= MoveFloor {
			return quoteAt(text, best), true
		}
	}
	if utf8.RuneCountInString(want) >= minFuzzyQuote {
		for _, s := range likeliest(text, want) {
			consider(s)
		}
	}
	if bestScore < MoveFloor {
		return Quote{}, false
	}
	return quoteAt(text, best), true
}

// between falls back to fewer words of prefix and suffix when the neighbours
// changed too.
func between(text string, q Quote) (span, bool) {
	before, after := strings.Fields(q.Prefix), strings.Fields(q.Suffix)
	if len(before) == 0 || len(after) == 0 {
		return span{}, false
	}
	limit := 4*len(q.Exact) + 64
	for _, words := range []int{QuoteContext, 3, 2, 1} {
		pre := strings.Join(before[max(0, len(before)-words):], " ")
		post := strings.Join(after[:min(len(after), words)], " ")
		// One short word is beside too much to say where anything is.
		if words == 1 && (len(pre) < 4 || len(post) < 4) {
			break
		}
		if s, ok := bracket(text, pre, post, limit); ok {
			return s, true
		}
		if words >= len(before) && words >= len(after) {
			continue
		}
	}
	return span{}, false
}

func bracket(text, pre, post string, limit int) (span, bool) {
	for from := 0; ; {
		i := strings.Index(text[from:], pre)
		if i < 0 {
			return span{}, false
		}
		start := from + i + len(pre)
		rest := text[start:min(len(text), start+limit+len(post))]
		if j := strings.Index(rest, post); j >= 0 {
			s := span{start, start + j}
			for s.start < s.end && text[s.start] == ' ' {
				s.start++
			}
			for s.end > s.start && text[s.end-1] == ' ' {
				s.end--
			}
			if s.end > s.start {
				return s, true
			}
		}
		from += i + 1
	}
}

func fold(s string) string { return strings.ToLower(collapse(s)) }

type trigram [3]rune

func trigrams(s string) map[trigram]struct{} {
	out := map[trigram]struct{}{}
	var g trigram
	n := 0
	for _, r := range s {
		g[0], g[1], g[2] = g[1], g[2], r
		if n++; n >= 3 {
			out[g] = struct{}{}
		}
	}
	return out
}

// similarity is Jaccard over trigrams; text too short for one is like only itself.
func similarity(a, b string) float64 {
	ta, tb := trigrams(a), trigrams(b)
	if len(ta) == 0 || len(tb) == 0 {
		if a == b {
			return 1
		}
		return 0
	}
	shared := 0
	for g := range ta {
		if _, ok := tb[g]; ok {
			shared++
		}
	}
	return float64(shared) / float64(len(ta)+len(tb)-shared)
}

// likeliest takes want folded and returns the best window plus variants of
// want's length, a quarter less and a quarter more, at whole words.
func likeliest(text, want string) []span {
	wanted := trigrams(want)
	width := utf8.RuneCountInString(want)
	if len(wanted) == 0 || width < 3 {
		return nil
	}
	starts := make([]int32, 0, len(text)+1)
	runes := make([]rune, 0, len(text))
	for i, r := range text {
		starts = append(starts, int32(i))
		runes = append(runes, unicode.ToLower(r))
	}
	starts = append(starts, int32(len(text)))
	if len(runes) < 3 {
		return nil
	}
	hit := make([]bool, len(runes)-2)
	for i := range hit {
		_, hit[i] = wanted[trigram{runes[i], runes[i+1], runes[i+2]}]
	}
	window := min(max(width-2, 1), len(hit))
	count := 0
	for i := range window {
		if hit[i] {
			count++
		}
	}
	bestAt, bestCount := 0, count
	for i := 1; i+window <= len(hit); i++ {
		if hit[i-1] {
			count--
		}
		if hit[i+window-1] {
			count++
		}
		if count > bestCount {
			bestAt, bestCount = i, count
		}
	}
	if bestCount == 0 {
		return nil
	}
	first, last := bestAt, bestAt+window-1
	for !hit[first] {
		first++
	}
	for !hit[last] {
		last--
	}
	var out []span
	for _, c := range [][2]int{{first, last + 3}, {first, first + width}, {first, first + width*3/4}, {first, first + width*5/4}} {
		from, to := c[0], min(max(c[1], c[0]+3), len(runes))
		for from < to && runes[from] == ' ' {
			from++
		}
		for from > 0 && runes[from-1] != ' ' {
			from--
		}
		for to < len(runes) && runes[to] != ' ' {
			to++
		}
		for to > from && runes[to-1] == ' ' {
			to--
		}
		out = append(out, span{int(starts[from]), int(starts[to])})
	}
	return out
}
