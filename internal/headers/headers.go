// Package headers reads a version's _headers file, in the form Netlify and
// Cloudflare Pages read: a path on a line of its own, and below it, indented,
// the response headers of the requests that match it. Only the headers in
// Allowed are taken.
package headers

import (
	"bytes"
	"fmt"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
)

// File is the path of the rules in a version.
const File = "_headers"

const (
	// MaxBytes is the largest file that is read; a larger one is ignored whole.
	MaxBytes = 64 << 10
	// MaxRules is how many paths are kept; the lines after them are ignored.
	MaxRules = 100
	maxLine  = 2000
)

const (
	CacheControl  = "Cache-Control"
	Link          = "Link"
	RobotsTag     = "X-Robots-Tag"
	AllowOrigin   = "Access-Control-Allow-Origin"
	ExposeHeaders = "Access-Control-Expose-Headers"
)

// Allowed lists the headers a file may set.
var Allowed = []string{CacheControl, Link, RobotsTag, AllowOrigin, ExposeHeaders}

// refused says why a header that people put in this file is not taken.
var refused = map[string]string{
	"Content-Security-Policy":             "the policy is the instance's: add sources with kazari.csp metadata",
	"Content-Security-Policy-Report-Only": "the policy is the instance's: add sources with kazari.csp metadata",
	"Set-Cookie":                          "a page host sets no cookie for a page",
	"Location":                            "a file's headers do not redirect",
	"Access-Control-Allow-Credentials":    "a page is never shared across origins with the visitor's credentials",
	"Access-Control-Allow-Methods":        "a page host answers GET and HEAD only, so no preflight request succeeds",
	"Access-Control-Allow-Headers":        "a page host answers GET and HEAD only, so no preflight request succeeds",
	"Access-Control-Max-Age":              "a page host answers GET and HEAD only, so no preflight request succeeds",
}

// Rules are the rules of one file, in its order.
type Rules struct {
	rules []rule
}

type rule struct {
	path []segment
	// rest has the rule match any path under path.
	rest    bool
	headers []Header
}

// captured reports a placeholder of the path that value names: other hosts
// fill it in, so the header would mean something else here.
func (rl *rule) captured(value string) (string, bool) {
	names := make([]string, 0, len(rl.path)+1)
	if rl.rest {
		names = append(names, ":splat")
	}
	for _, s := range rl.path {
		if s.placeholder {
			names = append(names, s.text)
		}
	}
	for _, name := range names {
		for rest := value; ; {
			i := strings.Index(rest, name)
			if i < 0 {
				break
			}
			rest = rest[i+len(name):]
			if rest == "" || !nameByte(rest[0]) {
				return name, true
			}
		}
	}
	return "", false
}

// segment is one path segment of a rule: literal text, or any one segment
// when it is a placeholder, whose text is then its name with the colon.
type segment struct {
	text        string
	placeholder bool
}

// Header is one header a rule sets, its name in canonical form.
type Header struct {
	Name  string
	Value string
}

// Problem is a line that was not understood, and so is ignored.
type Problem struct {
	Line    int
	Message string
}

func (p Problem) String() string {
	return fmt.Sprintf("%s line %d: %s", File, p.Line, p.Message)
}

// Parse reads the rules in data and lists the lines it ignored. A line that
// starts with "/" is a path however it is indented, as the hosts this file
// comes from read it, and every other line is a header of the path above.
func Parse(data []byte) (Rules, []Problem) {
	var out Rules
	var problems []Problem
	problem := func(n int, format string, args ...any) {
		problems = append(problems, Problem{n, fmt.Sprintf(format, args...)})
	}
	// cur is the rule header lines go to; nil below a path that was refused,
	// whose headers must not land on the path before it.
	var cur *rule
	keep := func() {
		if cur != nil && len(cur.headers) > 0 {
			out.rules = append(out.rules, *cur)
		}
		cur = nil
	}
	paths, n, refused := 0, 0, false
	for raw := range bytes.Lines(bytes.TrimPrefix(data, []byte("\ufeff"))) {
		n++
		text := strings.Trim(string(raw), " \t\r\n")
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		// A line that is no header either starts a rule that is refused:
		// what follows it was not meant for the path above.
		isPath := strings.HasPrefix(text, "/") || !strings.HasPrefix(text, "!") && !strings.Contains(strings.SplitN(text, "://", 2)[0], ":")
		var err error
		switch {
		case len(raw) > maxLine:
			err = fmt.Errorf("the line is longer than %d bytes", maxLine)
		case hasControl(text):
			err = fmt.Errorf("the line holds a control character")
		}
		if isPath {
			keep()
			refused = true
			if paths == MaxRules {
				problem(n, "a file holds at most %d paths, so this line and those after it are ignored", MaxRules)
				return out, problems
			}
			var r rule
			if err == nil {
				r, err = parsePath(text)
			}
			if err != nil {
				problem(n, "%s, so the headers below it are ignored", err)
				continue
			}
			paths++
			refused = false
			cur = &r
			continue
		}
		var h Header
		if err == nil {
			h, err = parseHeader(text)
		}
		switch {
		case err != nil:
			problem(n, "%s, so the header is ignored", err)
		case cur != nil:
			if name, found := cur.captured(h.Value); found {
				problem(n, "the value of %s uses %s, which is not filled in, so the header is ignored", h.Name, name)
				continue
			}
			cur.headers = append(cur.headers, h)
		case !refused:
			problem(n, "%s comes before the first path, so the header is ignored", h.Name)
		}
	}
	keep()
	return out, problems
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 && s[i] != '\t' || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func parsePath(p string) (rule, error) {
	var r rule
	if strings.Contains(p, "://") {
		return r, fmt.Errorf("a path on another host is not supported: start the path with /")
	}
	if !strings.HasPrefix(p, "/") {
		return r, fmt.Errorf("%q is neither a header (Name: value) nor a path, which starts with /", p)
	}
	if strings.ContainsAny(p, "?# \t") {
		return r, fmt.Errorf("the path %s has a space, a query or a fragment, which paths do not match", p)
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	if len(segs) == 1 && segs[0] == "" {
		segs = nil
	}
	for i, s := range segs {
		switch {
		case s == "":
			return r, fmt.Errorf("the path %s has an empty segment", p)
		case s == "*":
			if i != len(segs)-1 {
				return r, fmt.Errorf("the path %s has a * that is not at its end", p)
			}
			r.rest = true
		case strings.Contains(s, "*"):
			return r, fmt.Errorf("the path %s has a * that is not a segment of its own: write /*", p)
		case strings.HasPrefix(s, ":"):
			if !validName(s[1:]) {
				return r, fmt.Errorf("the placeholder %s must be a whole segment: a letter followed by letters, digits or _", s)
			}
			r.path = append(r.path, segment{text: s, placeholder: true})
		default:
			text, err := url.PathUnescape(s)
			if err != nil || strings.Contains(text, "/") {
				return r, fmt.Errorf("the path %s is not a valid URL path", p)
			}
			r.path = append(r.path, segment{text: text})
		}
	}
	return r, nil
}

func validName(s string) bool {
	if s == "" || !letter(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !nameByte(s[i]) {
			return false
		}
	}
	return true
}

func letter(c byte) bool   { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func nameByte(c byte) bool { return letter(c) || c >= '0' && c <= '9' || c == '_' }

func parseHeader(line string) (Header, error) {
	if strings.HasPrefix(line, "!") {
		return Header{}, fmt.Errorf("removing a header (%s) is not supported", line)
	}
	name, value, ok := strings.Cut(line, ":")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	if !ok || name == "" || value == "" {
		return Header{}, fmt.Errorf("%q is not a header: write Name: value", line)
	}
	name = textproto.CanonicalMIMEHeaderKey(name)
	if why, no := refused[name]; no {
		return Header{}, fmt.Errorf("%s cannot be set: %s", name, why)
	}
	if !slices.Contains(Allowed, name) {
		return Header{}, fmt.Errorf("%s cannot be set: a file sets only %s", name, strings.Join(Allowed, ", "))
	}
	if !ascii(value) {
		return Header{}, fmt.Errorf("the value of %s holds a character outside printable ASCII", name)
	}
	if name == CacheControl {
		cc, unknown := cacheControl(value)
		if unknown != "" {
			return Header{}, fmt.Errorf("Cache-Control holds %q, which is not a directive a file can set", unknown)
		}
		value = cc.String()
	}
	return Header{Name: name, Value: value}, nil
}

func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// Match returns the headers of every rule that matches path, a cleaned URL
// path that starts with "/", in the order of the file. A header that
// several lines set has their values joined by ", ".
func (r Rules) Match(path string) []Header {
	if len(r.rules) == 0 || !strings.HasPrefix(path, "/") {
		return nil
	}
	trimmed := strings.Trim(path, "/")
	var segs []string
	if trimmed != "" {
		segs = strings.Split(trimmed, "/")
	}
	var out []Header
	for i := range r.rules {
		rl := &r.rules[i]
		if !rl.match(segs) {
			continue
		}
	next:
		for _, h := range rl.headers {
			for j := range out {
				if out[j].Name == h.Name {
					out[j].Value += ", " + h.Value
					continue next
				}
			}
			out = append(out, h)
		}
	}
	return out
}

func (rl *rule) match(segs []string) bool {
	if len(segs) < len(rl.path) || (!rl.rest && len(segs) != len(rl.path)) {
		return false
	}
	for i, s := range rl.path {
		if !s.placeholder && s.text != segs[i] {
			return false
		}
	}
	return true
}
