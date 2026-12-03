// Package redirects reads a version's _redirects file: the rules that
// Netlify, Cloudflare Pages and GitLab Pages read alike. A rule redirects
// with 301 or 302, or with 200 serves another file of the same version.
package redirects

import (
	"bytes"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// File is the path of the rules in a version.
const File = "_redirects"

const (
	// MaxBytes is the largest file that is read; a larger one is ignored whole.
	MaxBytes = 64 << 10
	// MaxRules is how many rules are kept; the lines after them are ignored.
	MaxRules = 1000
	maxLine  = 2000
)

const splat = "splat"

// Rules are the rules of one file, in its order.
type Rules struct {
	rules []rule
}

type rule struct {
	from []segment
	// rest has the rule match any path under from, which :splat names.
	rest     bool
	to       []part
	status   int
	external bool
}

// segment is one path segment of a rule: literal text, or a placeholder
// when name is set.
type segment struct {
	text string
	name string
}

// part is a piece of a target: literal text, or the capture name names.
type part struct {
	text  string
	name  string
	query bool
}

// Problem is a line that was not understood, and so is ignored.
type Problem struct {
	Line    int
	Message string
}

func (p Problem) String() string {
	return fmt.Sprintf("%s line %d: %s", File, p.Line, p.Message)
}

// Target is what a matching rule answers with.
type Target struct {
	// Location is a path in the site, which starts with one "/" and may
	// have a query and a fragment, or an http(s) URL.
	Location string
	// Status is 301 or 302, or 200 to serve the file at Location.
	Status int
}

// Len is the number of rules.
func (r Rules) Len() int { return len(r.rules) }

// Size estimates the memory the rules hold, for a cache that keeps them.
func (r Rules) Size() int64 {
	const ruleBytes, pieceBytes = 96, 48
	n := int64(len(r.rules)) * ruleBytes
	for i := range r.rules {
		for _, s := range r.rules[i].from {
			n += pieceBytes + int64(len(s.text)+len(s.name))
		}
		for _, p := range r.rules[i].to {
			n += pieceBytes + int64(len(p.text)+len(p.name))
		}
	}
	return n
}

// Parse reads the rules in data and lists the lines it ignored.
func Parse(data []byte) (Rules, []Problem) {
	var out Rules
	var problems []Problem
	n := 0
	for line := range bytes.Lines(bytes.TrimPrefix(data, []byte("\ufeff"))) {
		n++
		fields := strings.Fields(string(line))
		if i := commentAt(fields); i >= 0 {
			fields = fields[:i]
		}
		if len(fields) == 0 {
			continue
		}
		if len(out.rules) == MaxRules {
			problems = append(problems, Problem{n, fmt.Sprintf("a file holds at most %d rules, so this line and those after it are ignored", MaxRules)})
			break
		}
		r, err := parseRule(line, fields)
		if err != nil {
			problems = append(problems, Problem{n, err.Error() + ", so the rule is ignored"})
			continue
		}
		out.rules = append(out.rules, r)
	}
	return out, problems
}

func commentAt(fields []string) int {
	for i, f := range fields {
		if strings.HasPrefix(f, "#") {
			return i
		}
	}
	return -1
}

func parseRule(line []byte, fields []string) (rule, error) {
	if len(line) > maxLine {
		return rule{}, fmt.Errorf("the line is longer than %d bytes", maxLine)
	}
	if hasControl(fields) {
		return rule{}, fmt.Errorf("the line holds a control character")
	}
	if len(fields) < 2 {
		return rule{}, fmt.Errorf("a rule needs a path and a target")
	}
	from, to := fields[0], fields[1]
	if strings.Contains(from, "://") {
		return rule{}, fmt.Errorf("a rule for another host is not supported: start the path with /")
	}
	if !strings.HasPrefix(from, "/") {
		return rule{}, fmt.Errorf("the path %s does not start with /", from)
	}
	if !strings.HasPrefix(to, "/") && !strings.Contains(to, "://") && strings.Contains(to, "=") {
		return rule{}, fmt.Errorf("matching a query parameter (%s) is not supported", to)
	}
	if i := slices.IndexFunc(fields[2:], func(f string) bool { return strings.Contains(f, "=") }); i >= 0 {
		return rule{}, fmt.Errorf("a condition (%s) is not supported", fields[2+i])
	}
	if len(fields) > 3 {
		return rule{}, fmt.Errorf("the text after the status (%s) is not understood", fields[3])
	}
	r := rule{status: 301}
	if len(fields) == 3 {
		status, err := parseStatus(fields[2])
		if err != nil {
			return rule{}, err
		}
		r.status = status
	}
	names, err := r.parseFrom(from)
	if err != nil {
		return rule{}, err
	}
	if err := r.parseTo(to, names); err != nil {
		return rule{}, err
	}
	return r, nil
}

func parseStatus(s string) (int, error) {
	if code, forced := strings.CutSuffix(s, "!"); forced {
		return 0, fmt.Errorf("a forced rule (%s) is not supported: a file always wins over a rule; write %s and remove the file", s, code)
	}
	switch s {
	case "301":
		return 301, nil
	case "302":
		return 302, nil
	case "200":
		return 200, nil
	}
	return 0, fmt.Errorf("status %s is not supported: use 301, 302 or 200", s)
}

func (r *rule) parseFrom(from string) (map[string]bool, error) {
	if strings.ContainsAny(from, "?#") {
		return nil, fmt.Errorf("the path %s has a query or a fragment, which rules do not match", from)
	}
	names := map[string]bool{}
	segs := strings.Split(strings.Trim(from, "/"), "/")
	if len(segs) == 1 && segs[0] == "" {
		segs = nil
	}
	for i, s := range segs {
		switch {
		case s == "":
			return nil, fmt.Errorf("the path %s has an empty segment", from)
		case s == "." || s == "..":
			return nil, fmt.Errorf("the path %s has a %s segment, which no request keeps", from, s)
		case s == "*":
			if i != len(segs)-1 {
				return nil, fmt.Errorf("the path %s has a * that is not at its end", from)
			}
			r.rest = true
			names[splat] = true
		case strings.Contains(s, "*"):
			return nil, fmt.Errorf("the path %s has a * that is not a segment of its own: write /*", from)
		case strings.HasPrefix(s, ":"):
			name := s[1:]
			if !validName(name) {
				return nil, fmt.Errorf("the placeholder %s must be a letter followed by letters, digits or _", s)
			}
			if names[name] || name == splat {
				return nil, fmt.Errorf("the placeholder %s is used twice or is the reserved :splat", s)
			}
			names[name] = true
			r.from = append(r.from, segment{name: name})
		default:
			text, err := url.PathUnescape(s)
			if err != nil || strings.Contains(text, "/") {
				return nil, fmt.Errorf("the path %s is not a valid URL path", from)
			}
			r.from = append(r.from, segment{text: text})
		}
	}
	return names, nil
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

func (r *rule) parseTo(to string, names map[string]bool) error {
	u, err := url.Parse(to)
	if err != nil {
		return fmt.Errorf("the target %s is not a valid URL", to)
	}
	// A Location is ASCII; url.Parse lets other bytes through.
	to = escapeNonASCII(to)
	path := to
	switch {
	case u.Scheme == "http" || u.Scheme == "https":
		if u.Host == "" || u.User != nil {
			return fmt.Errorf("the target %s must name its host in full", to)
		}
		if r.status == 200 {
			return fmt.Errorf("a rewrite (200) to another host is not supported: nothing is proxied; use 301 or 302")
		}
		r.external = true
		end := strings.Index(to, "://") + len("://")
		if i := strings.IndexAny(to[end:], "/?#"); i >= 0 {
			end += i
		} else {
			end = len(to)
		}
		r.to = append(r.to, part{text: to[:end]})
		path = to[end:]
	case u.Scheme != "" || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.HasPrefix(to, `/\`):
		return fmt.Errorf("the target %s must be a path that starts with one / or an http(s) URL", to)
	}
	query := false
	for path != "" {
		i := placeholderAt(path)
		if i < 0 {
			r.to = append(r.to, part{text: path})
			break
		}
		if i > 0 {
			r.to = append(r.to, part{text: path[:i]})
			query = query || strings.Contains(path[:i], "?")
		}
		end := i + 1
		for end < len(path) && nameByte(path[end]) {
			end++
		}
		// A name the path does not capture is text, as in /wiki/Help:Contents.
		if name := path[i+1 : end]; names[name] {
			r.to = append(r.to, part{name: name, query: query})
		} else {
			r.to = append(r.to, part{text: path[i:end]})
		}
		path = path[end:]
	}
	return nil
}

func hasControl(fields []string) bool {
	for _, s := range fields {
		for i := 0; i < len(s); i++ {
			if s[i] < 0x20 || s[i] == 0x7f {
				return true
			}
		}
	}
	return false
}

func escapeNonASCII(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] < 0x80 {
			b.WriteByte(s[i])
			continue
		}
		fmt.Fprintf(&b, "%%%02X", s[i])
	}
	return b.String()
}

// placeholderAt is the index of the first ":" that starts a name, -1 for
// none. A port is digits, so it never counts.
func placeholderAt(s string) int {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == ':' && letter(s[i+1]) {
			return i
		}
	}
	return -1
}

// Match returns the answer of the first rule that matches path, a cleaned
// URL path that starts with "/". A redirect to the path itself is no match.
func (r Rules) Match(path string) (Target, bool) {
	if len(r.rules) == 0 || !strings.HasPrefix(path, "/") {
		return Target{}, false
	}
	trimmed := strings.Trim(path, "/")
	var segs []string
	if trimmed != "" {
		segs = strings.Split(trimmed, "/")
	}
	for i := range r.rules {
		rl := &r.rules[i]
		captures, ok := rl.match(segs)
		if !ok {
			continue
		}
		loc := rl.target(captures)
		if !rl.external {
			// An empty capture leaves // behind, which a browser reads as
			// the start of a host.
			loc = collapseSlashes(loc)
			if rl.status != 200 && samePath(loc, path) {
				continue
			}
		}
		return Target{Location: loc, Status: rl.status}, true
	}
	return Target{}, false
}

// collapseSlashes makes one slash of each run in the path of loc.
func collapseSlashes(loc string) string {
	end := strings.IndexAny(loc, "?#")
	if end < 0 {
		end = len(loc)
	}
	if !strings.Contains(loc[:end], "//") {
		return loc
	}
	var b strings.Builder
	for i := 0; i < end; i++ {
		if loc[i] == '/' && i > 0 && loc[i-1] == '/' {
			continue
		}
		b.WriteByte(loc[i])
	}
	return b.String() + loc[end:]
}

func samePath(loc, path string) bool {
	u, err := url.Parse(loc)
	if err != nil {
		return false
	}
	return strings.Trim(u.Path, "/") == strings.Trim(path, "/")
}

func (rl *rule) match(segs []string) (map[string]string, bool) {
	if len(segs) < len(rl.from) || (!rl.rest && len(segs) != len(rl.from)) {
		return nil, false
	}
	var captures map[string]string
	for i, s := range rl.from {
		if s.name == "" {
			if s.text != segs[i] {
				return nil, false
			}
			continue
		}
		if captures == nil {
			captures = map[string]string{}
		}
		captures[s.name] = segs[i]
	}
	if rl.rest {
		if captures == nil {
			captures = map[string]string{}
		}
		captures[splat] = strings.Join(segs[len(rl.from):], "/")
	}
	return captures, true
}

func (rl *rule) target(captures map[string]string) string {
	var b strings.Builder
	for _, p := range rl.to {
		switch {
		case p.name == "":
			b.WriteString(p.text)
		case p.query:
			b.WriteString(url.QueryEscape(captures[p.name]))
		default:
			for i, seg := range strings.Split(captures[p.name], "/") {
				if i > 0 {
					b.WriteByte('/')
				}
				b.WriteString(url.PathEscape(seg))
			}
		}
	}
	return b.String()
}
