package site

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/headers"
)

// The parsed _headers files kept: a file of headers.MaxBytes parses to a few
// times its size.
const (
	headersCacheEntries = 512
	headersCacheBytes   = 8 << 20
)

// ownHeaders returns what the version's _headers sets for the path r asks for.
func (h *handler) ownHeaders(r *http.Request, p *artifact.Published) ([]headers.Header, error) {
	if p.HeadersHash == "" {
		return nil, nil
	}
	rules, ok := h.fileHeaders.Get(p.HeadersHash)
	if !ok {
		rc, err := h.blobs.Open(r.Context(), p.HeadersHash)
		if err != nil {
			return nil, fmt.Errorf("open blob %s for %s/%s: %w", p.HeadersHash, p.Slug, headers.File, err)
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, headers.MaxBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read %s/%s: %w", p.Slug, headers.File, err)
		}
		if len(data) <= headers.MaxBytes {
			rules, _ = headers.Parse(data)
		}
		h.fileHeaders.Add(p.HeadersHash, rules, 4*int64(len(data))+256)
	}
	clean, _, ok := cleanPath(r.URL.Path)
	if !ok {
		return nil, nil
	}
	return rules.Match("/" + clean), nil
}

// setOwnHeaders adds the version's own headers to a file's. A gated page
// keeps its Cache-Control, which no shared cache may hold, and is never
// opened to another origin.
func (h *handler) setOwnHeaders(hdr http.Header, p *artifact.Published, own []headers.Header) {
	for _, o := range own {
		switch o.Name {
		case headers.CacheControl:
			if !p.Gated() {
				hdr.Set(o.Name, capAges(o.Value, h.maxAge))
			}
		case headers.AllowOrigin, headers.ExposeHeaders:
			if !p.Gated() {
				hdr.Set(o.Name, o.Value)
			}
		default:
			hdr.Add(o.Name, o.Value)
		}
	}
}

// capAges returns a Cache-Control value with every lifetime in it cut to
// limit seconds: a cache must not hold a page past the time its slug can
// pass to someone else.
func capAges(value string, limit int64) string {
	parts := strings.Split(value, ",")
	for i, part := range parts {
		name, age, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "max-age", "s-maxage", "stale-while-revalidate", "stale-if-error":
		default:
			continue
		}
		digits := strings.Trim(strings.TrimSpace(age), `"`)
		if !isDigits(digits) {
			continue
		}
		// A number too long to parse is longer than any limit.
		if n, err := strconv.ParseInt(digits, 10, 64); err == nil && n <= limit {
			continue
		}
		parts[i] = " " + strings.TrimSpace(name) + "=" + strconv.FormatInt(limit, 10)
	}
	return strings.TrimSpace(strings.Join(parts, ","))
}
