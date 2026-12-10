package artifact

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"

	"github.com/PeterBooker/kazari/internal/csp"
	"github.com/PeterBooker/kazari/internal/headers"
	"github.com/PeterBooker/kazari/internal/redirects"
)

// Bounds on the checks after a publish.
const (
	checkFiles     = 100
	checkFileBytes = 2 << 20
	maxWarnings    = 10
)

// Parsed references depend only on content and path, so carried-over files
// are not read again.
const (
	DefaultCheckCacheEntries = 4096
	DefaultCheckCacheBytes   = 8 << 20
)

const (
	ruleCacheEntries = 256
	ruleCacheBytes   = 4 << 20
)

const (
	headerCacheEntries = 256
	headerCacheBytes   = 1 << 20
)

type ruleCheck struct {
	rules    redirects.Rules
	warnings []string
}

// warnings is advice only: the version is published either way.
func (s *Service) warnings(ctx context.Context, a *Artifact, files []File) []string {
	have := make(map[string]bool, len(files))
	for _, f := range files {
		have[f.Path] = true
	}
	var out []string
	if !hasIndex(have, "") {
		out = append(out, missingIndex(files, have))
	}
	policy := s.opts.CSP
	if s.opts.AllowCSPOverride && a.Metadata[MetaCSP] != "" {
		policy = csp.Merge(policy, a.Metadata[MetaCSP])
	}
	var rules ruleCheck
	if i := slices.IndexFunc(files, func(f File) bool { return f.Path == redirects.File }); i >= 0 {
		rules = s.ruleCheck(ctx, a, files[i])
	}
	c := checker{have: have, rules: rules.rules, policy: csp.Parse(policy), checkCSP: policy != "", override: s.opts.AllowCSPOverride, seen: map[string]bool{}}
	read := 0
	for _, f := range files {
		kind := checkKind(f.Path)
		if kind == "" || f.Size > checkFileBytes || read >= checkFiles {
			continue
		}
		read++
		key := refKey{hash: f.Hash, path: f.Path}
		refs, ok := s.refs.Get(key)
		if !ok {
			data, err := s.readBlob(ctx, f.Hash)
			if err != nil {
				s.opts.Logger.WarnContext(ctx, "reading a file to check it", "slug", a.Slug, "path", f.Path, "err", err)
				continue
			}
			refs = parseRefs(kind, f.Path, data)
			s.refs.Add(key, refs, entrySize(key, refs))
		}
		c.check(f.Path, refs)
	}
	out = append(out, c.out...)
	out = append(out, rules.warnings...)
	if i := slices.IndexFunc(files, func(f File) bool { return f.Path == headers.File }); i >= 0 {
		out = append(out, s.headerFileWarnings(ctx, a, files[i])...)
	}
	if a.Metadata[MetaFrameAncestors] != "" && a.Visibility.Gated() {
		out = append(out, fmt.Sprintf("%s has no effect while the page is %s: a page that needs a sign-in opens in no frame "+
			"on another site", MetaFrameAncestors, a.Visibility))
	}
	if len(out) > maxWarnings {
		out = append(out[:maxWarnings-1], fmt.Sprintf("and %d more problems of these kinds", len(out)-maxWarnings+1))
	}
	return printable(out)
}

func missingIndex(files []File, have map[string]bool) string {
	if dir, ok := commonDir(files); ok && hasIndex(have, dir) {
		return fmt.Sprintf("every path starts with %s/, so the page's address answers 404: publish the contents of %s, not the directory itself", dir, dir)
	}
	return "there is no index.html at the root, so the page's address answers 404: name the main page index.html"
}

// hasIndex mirrors the artifact hosts: index.md stands in for a missing
// index.html.
func hasIndex(have map[string]bool, dir string) bool {
	return have[path.Join(dir, "index.html")] || have[path.Join(dir, "index.md")]
}

func commonDir(files []File) (string, bool) {
	dir := ""
	for _, f := range files {
		top, _, nested := strings.Cut(f.Path, "/")
		if !nested || (dir != "" && top != dir) {
			return "", false
		}
		dir = top
	}
	return dir, dir != ""
}

func (s *Service) ruleCheck(ctx context.Context, a *Artifact, f File) ruleCheck {
	if f.Size > redirects.MaxBytes {
		return ruleCheck{warnings: []string{
			fmt.Sprintf("%s is larger than %d KiB, so none of its rules apply", f.Path, redirects.MaxBytes>>10)}}
	}
	if c, ok := s.rules.Get(f.Hash); ok {
		return c
	}
	data, err := s.readBlob(ctx, f.Hash)
	if err != nil {
		s.opts.Logger.WarnContext(ctx, "reading a file to check it", "slug", a.Slug, "path", f.Path, "err", err)
		return ruleCheck{}
	}
	rules, problems := redirects.Parse(data)
	c := ruleCheck{rules: rules}
	size := rules.Size() + int64(len(f.Hash)) + 64
	for _, p := range problems {
		c.warnings = append(c.warnings, p.String())
		size += int64(len(c.warnings[len(c.warnings)-1])) + 16
	}
	s.rules.Add(f.Hash, c, size)
	return c
}

func (s *Service) headerFileWarnings(ctx context.Context, a *Artifact, f File) []string {
	if f.Size > headers.MaxBytes {
		return []string{fmt.Sprintf("%s is larger than %d KiB, so none of its headers apply", f.Path, headers.MaxBytes>>10)}
	}
	if out, ok := s.headerWarnings.Get(f.Hash); ok {
		return out
	}
	data, err := s.readBlob(ctx, f.Hash)
	if err != nil {
		s.opts.Logger.WarnContext(ctx, "reading a file to check it", "slug", a.Slug, "path", f.Path, "err", err)
		return nil
	}
	_, problems := headers.Parse(data)
	var out []string
	size := int64(len(f.Hash)) + 64
	for _, p := range problems {
		out = append(out, p.String())
		size += int64(len(out[len(out)-1])) + 16
	}
	s.headerWarnings.Add(f.Hash, out, size)
	return out
}

func (s *Service) readBlob(ctx context.Context, hash string) ([]byte, error) {
	rc, err := s.blobs.Open(ctx, hash)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, checkFileBytes))
}

func checkKind(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".html", ".htm":
		return "html"
	case ".css":
		return "css"
	}
	return ""
}

type reference struct {
	remote bool
	target string
	// dir is set when the reference ends in a slash, which the directory's
	// index answers.
	dir       bool
	origin    string
	directive string
}

func parseRefs(kind, file string, data []byte) []reference {
	p := refParser{from: file, seen: map[reference]bool{}}
	if kind == "html" {
		p.html(data)
	} else {
		p.css(data)
	}
	return p.refs
}

type refParser struct {
	from string
	seen map[reference]bool
	refs []reference
}

func (p *refParser) add(r reference) {
	if p.seen[r] {
		return
	}
	p.seen[r] = true
	p.refs = append(p.refs, r)
}

func (p *refParser) html(data []byte) {
	z := html.NewTokenizer(bytes.NewReader(data))
	inStyle := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			return
		case html.TextToken:
			if inStyle {
				p.css(z.Text())
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "style" {
				inStyle = false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			attrs := map[string]string{}
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				attrs[string(k)] = string(v)
			}
			tag := string(name)
			if tag == "style" {
				inStyle = true
				continue
			}
			ref, directive := resource(tag, attrs)
			if ref != "" {
				p.ref(ref, directive)
			}
		}
	}
}

func resource(tag string, attrs map[string]string) (string, string) {
	switch tag {
	case "script":
		return attrs["src"], "script-src"
	case "img":
		return attrs["src"], "img-src"
	case "iframe":
		return attrs["src"], "frame-src"
	case "video", "audio", "source", "track":
		return attrs["src"], "media-src"
	case "link":
		rel := strings.Fields(strings.ToLower(attrs["rel"]))
		switch {
		case slices.Contains(rel, "stylesheet"):
			return attrs["href"], "style-src"
		case slices.Contains(rel, "icon"):
			return attrs["href"], "img-src"
		case slices.Contains(rel, "manifest"):
			return attrs["href"], "manifest-src"
		}
	}
	return "", ""
}

var (
	cssImport = regexp.MustCompile(`@import\s+(?:url\(\s*)?["']?([^"')\s;]+)`)
	cssURL    = regexp.MustCompile(`url\(\s*["']?([^"')]+?)["']?\s*\)`)
)

func (p *refParser) css(data []byte) {
	for _, m := range cssImport.FindAllSubmatch(data, -1) {
		p.ref(string(m[1]), "style-src")
	}
	for _, m := range cssURL.FindAllSubmatch(data, -1) {
		ref := string(m[1])
		directive := "img-src"
		switch strings.ToLower(path.Ext(strings.SplitN(ref, "?", 2)[0])) {
		case ".woff", ".woff2", ".ttf", ".otf", ".eot":
			directive = "font-src"
		case ".css":
			continue // an @import, checked above
		}
		p.ref(ref, directive)
	}
}

func (p *refParser) ref(ref, directive string) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "#") {
		return
	}
	u, err := url.Parse(ref)
	if err != nil {
		return
	}
	if strings.HasPrefix(ref, "//") {
		u.Scheme = "https"
	}
	switch {
	case u.Scheme == "http" || u.Scheme == "https":
		p.add(reference{remote: true, target: u.String(), origin: u.Scheme + "://" + u.Host, directive: directive})
	case u.Scheme == "" && u.Host == "" && u.Path != "":
		target, dir := p.local(u.Path)
		p.add(reference{target: target, dir: dir})
	}
}

func (p *refParser) local(ref string) (string, bool) {
	target := ref
	if !strings.HasPrefix(target, "/") {
		target = path.Join(path.Dir("/"+p.from), target)
	}
	target = strings.TrimPrefix(path.Clean(target), "/")
	if strings.HasSuffix(ref, "/") || target == "" {
		return strings.TrimPrefix(target+"/index.html", "/"), true
	}
	return target, false
}

type checker struct {
	have     map[string]bool
	rules    redirects.Rules // answer paths the version has no file for
	policy   map[string][]string
	checkCSP bool
	override bool
	seen     map[string]bool
	out      []string
}

func (c *checker) warn(key, msg string) {
	if c.seen[key] {
		return
	}
	c.seen[key] = true
	c.out = append(c.out, msg)
}

// printable escapes what would end a warning's line or drive a terminal: a reference's path is
// percent-decoded and a file's name may hold such characters, so the page chooses them, and a
// warning is printed as a line by the CLI and in a job's log.
func printable(ws []string) []string {
	for i, w := range ws {
		ws[i] = escapeUnprintable(w)
	}
	return ws
}

func escapeUnprintable(s string) string {
	unprintable := func(r rune) bool { return !unicode.IsPrint(r) }
	if !strings.ContainsFunc(s, unprintable) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unprintable(r) {
			b.WriteString(url.PathEscape(string(r)))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (c *checker) check(file string, refs []reference) {
	for _, r := range refs {
		if r.remote {
			c.remote(file, r)
		} else if !c.exists(r) && !c.ruled(r.target) {
			c.warn("missing "+r.target, fmt.Sprintf("%s refers to %s, which is not in this version", file, r.target))
		}
	}
}

func (c *checker) exists(r reference) bool {
	if r.dir {
		return hasIndex(c.have, path.Dir(r.target))
	}
	return c.have[r.target] || c.have[r.target+".html"]
}

func (c *checker) ruled(target string) bool {
	t, ok := c.rules.Match("/" + target)
	if !ok {
		return false
	}
	u, err := url.Parse(t.Location)
	if err != nil {
		return false
	}
	to := strings.Trim(u.Path, "/")
	return u.Host != "" || c.have[to] || hasIndex(c.have, to) || c.have[to+".html"]
}

func (c *checker) remote(file string, r reference) {
	if !c.checkCSP {
		return
	}
	sources, ok := csp.Sources(c.policy, r.directive)
	if !ok || csp.Allows(sources, r.target) {
		return
	}
	fix := "ship the file in the artifact instead"
	if c.override {
		fix += fmt.Sprintf(", or add %s to %s with kazari.csp metadata", r.origin, r.directive)
	}
	c.warn(r.directive+" "+r.origin, fmt.Sprintf("%s loads %s, which the page's Content-Security-Policy (%s) blocks: %s",
		file, r.target, r.directive, fix))
}

type refKey struct{ hash, path string }

// entrySize estimates an entry's memory; directives are constants and cost nothing.
func entrySize(k refKey, refs []reference) int64 {
	const entryOverhead, refOverhead = 160, 64
	n := int64(entryOverhead + len(k.hash) + len(k.path))
	for _, r := range refs {
		n += refOverhead + int64(len(r.target)+len(r.origin))
	}
	return n
}

// pageTitle names an artifact created without a name.
func (s *Service) pageTitle(ctx context.Context, files []File) string {
	i := slices.IndexFunc(files, func(f File) bool { return f.Path == "index.html" })
	if i < 0 || files[i].Size > checkFileBytes {
		return ""
	}
	data, err := s.readBlob(ctx, files[i].Hash)
	if err != nil {
		return ""
	}
	return PageTitle(data)
}

// PageTitle is the first <title>, whitespace collapsed and cut to a valid name.
func PageTitle(data []byte) string {
	z := html.NewTokenizer(bytes.NewReader(data))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken:
			if name, _ := z.TagName(); string(name) != "title" {
				continue
			}
			if z.Next() != html.TextToken {
				return ""
			}
			title := strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return ' '
				}
				return r
			}, string(z.Text()))
			title = strings.Join(strings.Fields(title), " ")
			title = strings.TrimRight(truncate(title, NameMaxBytes), " ")
			if ValidateName(title) != nil {
				return ""
			}
			return title
		}
	}
}
