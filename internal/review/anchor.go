package review

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What an anchor points at.
const (
	AnchorText    = "text"
	AnchorElement = "element"
	AnchorPoint   = "point"
	AnchorPage    = "page"
)

// Bytes an anchor's fields may hold.
const (
	maxHashBytes     = 512
	maxSelectorBytes = 1024
	maxTagBytes      = 64
	maxIDBytes       = 256
	// MaxElementText is the characters of an element's own text an anchor
	// keeps.
	MaxElementText = 256
)

// Anchor is what a thread points at, with enough beside it to find the spot
// again in a version where the markup changed. Its JSON is how a store
// keeps it.
type Anchor struct {
	// Version and Path say which copy of which file: the thread's own, or
	// a placement's.
	Version int    `json:"version"`
	Path    string `json:"path"`
	// Hash is the fragment of the page's address, with its #, the only
	// state of a view that the next reader can be given back.
	Hash string `json:"hash,omitempty"`
	Kind string `json:"kind"`
	// Quote is set for AnchorText.
	Quote *Quote `json:"quote,omitempty"`
	// Element is set for AnchorElement and AnchorPoint, and says where the
	// quote of an AnchorText was.
	Element *Element `json:"element,omitempty"`
	// Point is set for AnchorPoint.
	Point *Point `json:"point,omitempty"`
	// Viewport is the reader's window when they wrote.
	Viewport *Viewport `json:"viewport,omitempty"`
}

// Quote is words of the page with the text either side, so one of several
// occurrences can be told from the others.
type Quote struct {
	Exact  string `json:"exact"`
	Prefix string `json:"prefix,omitempty"`
	Suffix string `json:"suffix,omitempty"`
}

// Element names an element by more than its place in the tree, which a
// page written again from nothing does not keep: its tag, its id and its
// own text usually stay.
type Element struct {
	Selector string `json:"selector,omitempty"`
	Tag      string `json:"tag"`
	ID       string `json:"id,omitempty"`
	Text     string `json:"text,omitempty"`
}

// Point is a spot as fractions of its element's box, which neither a scroll
// nor a reflow moves.
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Viewport is a browser window in CSS pixels and its pixel ratio.
type Viewport struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	DPR    float64 `json:"dpr,omitempty"`
}

// PageAnchor points at a whole file of a version.
func PageAnchor(version int, path string) Anchor {
	return Anchor{Version: version, Path: path, Kind: AnchorPage}
}

// clean returns a as a store keeps it for a thread on path of version: text
// with its whitespace collapsed, context cut to QuoteContext, and nothing
// its kind does not use. ErrInvalid for an anchor that does not hold what
// its kind needs or holds more than the limits.
func (a Anchor) clean(version int, path string) (Anchor, error) {
	out := Anchor{Version: version, Path: path, Kind: a.Kind}
	if len(a.Hash) > maxHashBytes {
		return Anchor{}, Errorf(ErrInvalid, "the anchor's hash is longer than %d bytes", maxHashBytes)
	}
	if a.Hash != "" {
		if err := checkText("the anchor's hash", a.Hash, false); err != nil {
			return Anchor{}, err
		}
		if !strings.HasPrefix(a.Hash, "#") {
			return Anchor{}, Errorf(ErrInvalid, "the anchor's hash starts with #")
		}
		if !isFragment(a.Hash[1:]) {
			return Anchor{}, Errorf(ErrInvalid, "the anchor's hash is a URL fragment, its spaces and other characters percent-encoded")
		}
		out.Hash = a.Hash
	}
	if v := a.Viewport; v != nil && v.Width > 0 && v.Height > 0 && v.Width <= 100_000 && v.Height <= 100_000 {
		vp := Viewport{Width: v.Width, Height: v.Height}
		if v.DPR > 0 && v.DPR <= 16 && !math.IsNaN(v.DPR) {
			vp.DPR = v.DPR
		}
		out.Viewport = &vp
	}

	var err error
	switch a.Kind {
	case AnchorPage:
		return out, nil
	case AnchorText:
		if out.Quote, err = a.Quote.clean(); err != nil {
			return Anchor{}, err
		}
		if a.Element != nil && a.Element.Tag != "" {
			if out.Element, err = a.Element.clean(); err != nil {
				return Anchor{}, err
			}
		}
	case AnchorElement, AnchorPoint:
		if out.Element, err = a.Element.clean(); err != nil {
			return Anchor{}, err
		}
		if a.Kind == AnchorElement {
			break
		}
		p := a.Point
		if p == nil || !(p.X >= 0 && p.X <= 1 && p.Y >= 0 && p.Y <= 1) {
			return Anchor{}, Errorf(ErrInvalid, "a point anchor needs x and y from 0 to 1, as fractions of its element's box")
		}
		out.Point = &Point{X: p.X, Y: p.Y}
	default:
		return Anchor{}, Errorf(ErrInvalid, "an anchor's kind is text, element, point or page")
	}
	return out, nil
}

func (q *Quote) clean() (*Quote, error) {
	if q == nil {
		return nil, Errorf(ErrInvalid, "a text anchor needs a quote")
	}
	out := Quote{Exact: collapse(q.Exact), Prefix: collapse(q.Prefix), Suffix: collapse(q.Suffix)}
	for _, s := range []string{out.Exact, out.Prefix, out.Suffix} {
		if err := checkText("the quote", s, false); err != nil {
			return nil, err
		}
	}
	switch n := utf8.RuneCountInString(out.Exact); {
	case n == 0:
		return nil, Errorf(ErrInvalid, "a text anchor needs a quote")
	case n > MaxQuote:
		return nil, Errorf(ErrInvalid, "the quote is longer than %d characters", MaxQuote)
	}
	out.Prefix = lastRunes(out.Prefix, QuoteContext)
	out.Suffix = firstRunes(out.Suffix, QuoteContext)
	return &out, nil
}

func (e *Element) clean() (*Element, error) {
	if e == nil || e.Tag == "" {
		return nil, Errorf(ErrInvalid, "the anchor needs its element's tag")
	}
	out := Element{Selector: e.Selector, Tag: strings.ToLower(e.Tag), ID: e.ID, Text: firstRunes(collapse(e.Text), MaxElementText)}
	for _, f := range []struct {
		name, s string
		max     int
	}{
		{"the element's selector", out.Selector, maxSelectorBytes},
		{"the element's tag", out.Tag, maxTagBytes},
		{"the element's id", out.ID, maxIDBytes},
		{"the element's text", out.Text, MaxElementText * utf8.UTFMax},
	} {
		if len(f.s) > f.max {
			return nil, Errorf(ErrInvalid, "%s is longer than %d bytes", f.name, f.max)
		}
		if err := checkText(f.name, f.s, false); err != nil {
			return nil, err
		}
	}
	// A selector or an id the comment layer could not have written is left
	// out: the element is then found by its tag and its text.
	if !isSelector(out.Selector) {
		out.Selector = ""
	}
	if strings.ContainsFunc(out.ID, unicode.IsSpace) {
		out.ID = ""
	}
	return &out, nil
}

// isFragment reports whether s is the fragment of an address as a browser
// gives it: printable ASCII, with a space and the characters ", <, > and `
// percent-encoded, as is every other character.
func isFragment(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f || strings.IndexByte("\"<>`", c) >= 0 {
			return false
		}
	}
	return true
}

// isSelector reports whether s is a selector as the comment layer writes
// one: parts joined by " > ", each a tag and its :nth-of-type, the first of
// them possibly an id instead.
func isSelector(s string) bool {
	if s == "" {
		return true
	}
	for i, part := range strings.Split(s, " > ") {
		if id, ok := strings.CutPrefix(part, "#"); ok && i == 0 {
			if !isCSSIdent(id) {
				return false
			}
			continue
		}
		tag, rest, ok := strings.Cut(part, ":nth-of-type(")
		n, ok2 := strings.CutSuffix(rest, ")")
		if !ok || !ok2 || !isTag(tag) || n == "" || n[0] == '0' || strings.ContainsFunc(n, func(r rune) bool { return r < '0' || r > '9' }) {
			return false
		}
	}
	return true
}

// isTag reports whether s is an element's name in lower case.
func isTag(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// isCSSIdent reports whether s is an id as CSS.escape writes it: letters,
// digits, - and _, any character beyond ASCII but a space, and a backslash
// before a hex code and a space or before one punctuation character.
func isCSSIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '\\':
			j := i + 1
			for j < len(s) && j-i <= 6 && isHex(s[j]) {
				j++
			}
			switch {
			case j > i+1 && j < len(s) && s[j] == ' ':
				i = j + 1
			case j == i+1 && j < len(s) && strings.IndexByte(cssPunct, s[j]) >= 0:
				i = j + 1
			default:
				return false
			}
			continue
		case r >= utf8.RuneSelf:
			if unicode.IsSpace(r) {
				return false
			}
		case (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_':
			return false
		}
		i += size
	}
	return true
}

// cssPunct is the ASCII punctuation CSS.escape puts a backslash before.
const cssPunct = "!\"#$%&'()*+,./:;<=>?@[\\]^`{|}~"

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// collapse trims s and turns each run of white space into one space.
func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// firstRunes returns the first n characters of s, without the white space
// a cut leaves at their end.
func firstRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return strings.TrimSpace(s[:i])
		}
		n--
	}
	return s
}

// lastRunes returns the last n characters of s, without the white space a
// cut leaves at their start.
func lastRunes(s string, n int) string {
	for i := len(s); i > 0; n-- {
		if n == 0 {
			return strings.TrimSpace(s[i:])
		}
		_, size := utf8.DecodeLastRuneInString(s[:i])
		i -= size
	}
	return s
}
