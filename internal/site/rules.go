package site

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/headers"
	"github.com/PeterBooker/kazari/internal/redirects"
	"github.com/PeterBooker/kazari/internal/views"
)

// The parsed _redirects files kept, each charged what it holds.
const (
	rulesCacheEntries = 512
	rulesCacheBytes   = 8 << 20
	ruleEntryBytes    = 160
)

// serveRule answers a path no file of the version has with the first rule
// of its _redirects that matches. It reports false, having written nothing,
// when no rule does or a rewrite names a file the version lacks.
func (h *handler) serveRule(w http.ResponseWriter, r *http.Request, p *artifact.Published, access views.Access, pinned bool, clean string) (bool, error) {
	rules, err := h.versionRules(r, p)
	if err != nil {
		return false, err
	}
	t, ok := rules.Match("/" + clean)
	if !ok {
		return false, nil
	}
	if t.Status != http.StatusOK {
		h.setCommonHeaders(w, p, pinned)
		w.Header().Set("Location", withQuery(t.Location, r.URL.RawQuery))
		w.WriteHeader(t.Status)
		return true, nil
	}
	target, dir, ok := rewritePath(t.Location)
	if !ok {
		return false, nil
	}
	if dir {
		target = path.Join(target, indexFile)
	}
	if target == redirects.File || target == headers.File {
		return false, nil
	}
	f, found, err := h.file(r, p, target)
	if err == nil && !found && !dir {
		// The address does not change, so a directory is not redirected to.
		f, found, err = h.file(r, p, path.Join(target, indexFile))
	}
	if page, ok := pageName(target); ok && err == nil && !found && !dir {
		f, found, err = h.file(r, p, page)
	}
	if err != nil || !found {
		return false, err
	}
	h.serveFile(w, r, p, access, pinned, f)
	return true, nil
}

func (h *handler) versionRules(r *http.Request, p *artifact.Published) (redirects.Rules, error) {
	f, found, err := h.file(r, p, redirects.File)
	if err != nil || !found || f.Size > redirects.MaxBytes {
		return redirects.Rules{}, err
	}
	if rules, ok := h.rules.Get(f.Hash); ok {
		return rules, nil
	}
	rc, err := h.blobs.Open(r.Context(), f.Hash)
	if err != nil {
		return redirects.Rules{}, fmt.Errorf("open blob %s for %s/%s: %w", f.Hash, p.Slug, f.Path, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, redirects.MaxBytes))
	if err != nil {
		return redirects.Rules{}, fmt.Errorf("read %s/%s: %w", p.Slug, f.Path, err)
	}
	rules, _ := redirects.Parse(data)
	h.rules.Add(f.Hash, rules, rules.Size()+int64(len(f.Hash))+ruleEntryBytes)
	return rules, nil
}

// rewritePath is the path a rewrite's target names, as cleanPath returns it.
func rewritePath(loc string) (clean string, dir, ok bool) {
	u, err := url.Parse(loc)
	if err != nil {
		return "", false, false
	}
	return cleanPath(u.Path)
}

// withQuery adds the request's query to a target that has none, ahead of
// its fragment.
func withQuery(loc, query string) string {
	if query == "" || strings.Contains(loc, "?") {
		return loc
	}
	base, frag, hasFrag := strings.Cut(loc, "#")
	if hasFrag {
		return base + "?" + query + "#" + frag
	}
	return base + "?" + query
}
