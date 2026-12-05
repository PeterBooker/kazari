package middleware

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/PeterBooker/kazari/internal/errcode"
)

// SecurityHeaders sets defaults before the handler runs, so it can override them.
func SecurityHeaders() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cache-Control", "no-store")
			next.ServeHTTP(w, r)
		})
	}
}

// PageCSP forbids inline script and style, so a name an artifact or person chose can never run.
const PageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

const formActionSelf = "form-action 'self'"

var safeOrigin = regexp.MustCompile(`^https?://[A-Za-z0-9.\-]+(:[0-9]+)?$|^http://\[::1\](:[0-9]+)?$`)

// PageCSPFor adds targets' origins to form-action, which browsers also apply to
// the redirect after a submission. Empty, unparsable or non-plain targets are dropped.
func PageCSPFor(targets ...string) string {
	list := formActionSelf
	for _, t := range targets {
		u, err := url.Parse(t)
		if err != nil || t == "" {
			continue
		}
		origin := u.Scheme + "://" + u.Host
		if safeOrigin.MatchString(origin) && !strings.Contains(list, " "+origin) {
			list += " " + origin
		}
	}
	return strings.Replace(PageCSP, formActionSelf, list, 1)
}

// Navigation reports whether r loads a page into a tab. Without Fetch Metadata, Accept decides.
func Navigation(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// Embedded reports whether r comes from a page on another host (a sibling
// artifact's too) and is not a tab load: a frame, object, script, image or
// fetch. A request without Fetch Metadata is not.
func Embedded(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
	default:
		return false
	}
	return !topLevel(r)
}

// Unprompted reports whether another host's page started this page load
// without a click; browsers mark clicked loads with Sec-Fetch-User.
func Unprompted(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
	default:
		return false
	}
	return topLevel(r) && r.Header.Get("Sec-Fetch-User") != "?1"
}

// topLevel: browsers that sent the mode before the destination send no destination.
func topLevel(r *http.Request) bool {
	dest := r.Header.Get("Sec-Fetch-Dest")
	return r.Header.Get("Sec-Fetch-Mode") == "navigate" && (dest == "" || dest == "document")
}

// SameOrigin reports whether a form post comes from a page of origin
// (scheme://host[:port], as configured, never from the request). Same-site is
// not enough: sibling artifact hosts run member-authored script. Origin "null"
// (no-referrer policy) defers to Sec-Fetch-Site; with neither header the
// caller's __Host- cookie and form token still hold.
func SameOrigin(r *http.Request, origin string) bool {
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		return strings.EqualFold(o, origin)
	}
	return sameOriginFetch(r)
}

// SameHost is SameOrigin for an unconfigured origin, such as an artifact host: the request's own host.
func SameHost(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		u, err := url.Parse(o)
		return err == nil && strings.EqualFold(u.Host, r.Host)
	}
	return sameOriginFetch(r)
}

func sameOriginFetch(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "same-origin"
}

// Pages guards the control host's HTML pages at origin: PageCSP, no framing,
// readable by its own origin alone. A write must come from the origin's pages, a
// read from them or a navigation; artifact script is same-site, so cookies alone
// cannot tell it from the person.
func Pages(origin string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", PageCSP)
			h.Set("X-Frame-Options", "DENY")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			if !pageRequest(r, origin) {
				SetErrorCode(r.Context(), errcode.Forbidden)
				http.Error(w, "This request did not come from this server's own pages.", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func pageRequest(r *http.Request, origin string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return SameOrigin(r, origin)
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	// A link followed from elsewhere, into a tab and never a frame.
	return topLevel(r)
}
