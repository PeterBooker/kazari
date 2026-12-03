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

// The headers a file may set.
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
	"Location":                            "redirects belong in _redirects",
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

// segment is one path segment of a rule: literal text, or any one segment
// when it is a placeholder.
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

// Len is the number of paths with at least one header.
func (r Rules) Len() int { return len(r.rules) }

// Parse reads the rules in data and lists the lines it ignored.
func Parse(data []byte) (Rules, []Problem) {
	var out Rules
	var problems []Problem
	problem := func(n int, format string, args ...any) {
		problems = append(problems, Problem{n, fmt.Sprintf(format, args...)})
	}
	// cur is the rule header lines go to; nil below a path that was refused.
	var cur *rule
	paths, n := 0, 0
	for raw := range bytes.Lines(data) {
		n++
		line := strings.TrimRight(string(raw), " \t\r\n")
		text := strings.TrimLeft(line, " \t")
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if len(line) > maxLine || hasControl(text) {
			problem(n, "the line is longer than %d bytes or holds a control character, so it is ignored", maxLine)
			continue
		}
		if text == line {
			if cur != nil && len(cur.headers) > 0 {
				out.rules = append(out.rules, *cur)
			}
			cur = nil
			if paths == MaxRules {
				problem(n, "a file holds at most %d paths, so this line and those after it are ignored", MaxRules)
				return out, problems
			}
			r, err := parsePath(text)
			if err != nil {
				problem(n, "%s, so the headers below it are ignored", err)
				continue
			}
			paths++
			cur = &r
			continue
		}
		h, err := parseHeader(text)
		if err != nil {
			problem(n, "%s, so the header is ignored", err)
			continue
		}
		if cur != nil {
			cur.headers = append(cur.headers, h)
		}
	}
	if cur != nil && len(cur.headers) > 0 {
		out.rules = append(out.rules, *cur)
	}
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
		if strings.Contains(p, ":") {
			return r, fmt.Errorf("%q is not indented, so it reads as a path, and a path starts with /", p)
		}
		return r, fmt.Errorf("the path %s does not start with /", p)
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
			r.path = append(r.path, segment{placeholder: true})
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
	for _, allowed := range Allowed {
		if name == allowed {
			if !ascii(value) {
				return Header{}, fmt.Errorf("the value of %s holds a character outside printable ASCII", name)
			}
			return Header{Name: name, Value: value}, nil
		}
	}
	return Header{}, fmt.Errorf("%s cannot be set: a file sets only %s", name, strings.Join(Allowed, ", "))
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
