package views

import (
	"net/netip"
	"strings"
)

// maxHost is the longest DNS name.
const maxHost = 253

// ReferrerHost is the host of an http or https referer, lower-cased, without a
// port or a leading "www.", or "" for one not worth keeping: another kind of
// URL, an IP address, a name that is not a host, or a page of this instance,
// the apex or under base.
func ReferrerHost(referer, base string) string {
	rest, ok := cutScheme(referer)
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, "/?#\\"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		rest = rest[i+1:]
	}
	if strings.HasPrefix(rest, "[") {
		return ""
	}
	if i := strings.IndexByte(rest, ':'); i >= 0 {
		rest = rest[:i]
	}
	host := strings.TrimSuffix(strings.ToLower(rest), ".")
	if host == "" || len(host) > maxHost || !hostname(host) {
		return ""
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return ""
	}
	base = strings.ToLower(base)
	if host == base || strings.HasSuffix(host, "."+base) {
		return ""
	}
	return strings.TrimPrefix(host, "www.")
}

func cutScheme(s string) (string, bool) {
	for _, scheme := range []string{"https://", "http://"} {
		if len(s) >= len(scheme) && strings.EqualFold(s[:len(scheme)], scheme) {
			return s[len(scheme):], true
		}
	}
	return "", false
}

// hostname is letters, digits, hyphens and dots, with no empty label.
func hostname(h string) bool {
	if h[0] == '.' || h[len(h)-1] == '.' || strings.Contains(h, "..") {
		return false
	}
	for i := range len(h) {
		c := h[i]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}
