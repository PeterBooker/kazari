package review

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	AnchorText    = "text"
	AnchorElement = "element"
	AnchorPoint   = "point"
	AnchorPage    = "page"
)

// Byte limits of an anchor's fields.
const (
	maxHashBytes     = 512
	maxSelectorBytes = 1024
	maxTagBytes      = 64
	maxIDBytes       = 256
	// MaxElementText is in characters.
	MaxElementText = 256
)

// Anchor carries enough beside the target to find it again after the markup
// changed. Its JSON is how a store keeps it.
type Anchor struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
	// Hash includes its #: the only view state the next reader can be given back.
	Hash  string `json:"hash,omitempty"`
	Kind  string `json:"kind"`
	Quote *Quote `json:"quote,omitempty"`
	// Element is also set for AnchorText, as where the quote was.
	Element  *Element  `json:"element,omitempty"`
	Point    *Point    `json:"point,omitempty"`
	Viewport *Viewport `json:"viewport,omitempty"`
}

// Prefix and Suffix tell one of several occurrences from the others.
type Quote struct {
	Exact  string `json:"exact"`
	Prefix string `json:"prefix,omitempty"`
	Suffix string `json:"suffix,omitempty"`
}

// Element is named by more than its tree position, which a rewritten page
// loses; tag, id and own text usually stay.
type Element struct {
	Selector string `json:"selector,omitempty"`
	Tag      string `json:"tag"`
	ID       string `json:"id,omitempty"`
	Text     string `json:"text,omitempty"`
}

// Point is fractions of its element's box, which neither scroll nor reflow moves.
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Viewport is in CSS pixels.
type Viewport struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	DPR    float64 `json:"dpr,omitempty"`
}

func PageAnchor(version int, path string) Anchor {
	return Anchor{Version: version, Path: path, Kind: AnchorPage}
}

// clean returns ErrInvalid for an anchor missing what its kind needs or over the limits.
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

// isFragment matches a browser's form: printable ASCII with space and ", <, >, ` percent-encoded.
func isFragment(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f || strings.IndexByte("\"<>`", c) >= 0 {
			return false
		}
	}
	return true
}

// isSelector matches what the comment layer writes: parts joined by " > ", each
// a tag and :nth-of-type, the first possibly an id.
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

// isCSSIdent matches CSS.escape output.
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

const cssPunct = "!\"#$%&'()*+,./:;<=>?@[\\]^`{|}~"

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

func firstRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return strings.TrimSpace(s[:i])
		}
		n--
	}
	return s
}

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
