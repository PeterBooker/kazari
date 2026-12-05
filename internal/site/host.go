package site

import (
	"net"
	"strconv"
	"strings"

	"github.com/PeterBooker/kazari/internal/artifact"
)

// maxVersionDigits keeps the version within an int.
const maxVersionDigits = 9

// Host is what an artifact host's name says: which artifact, and which
// version of it (0 for the published one).
type Host struct {
	Slug    string
	Version int
}

// Label is the host's canonical label, the one ParseHost reads back.
func (h Host) Label() string { return artifact.HostLabel(h.Slug, h.Version) }

// ParseHost parses <slug>.<base> and <slug>--v<N>.<base>, ignoring case and
// port. ok is false unless host is one valid slug label under base with a
// canonical version. Reserved labels such as api parse like any other.
func ParseHost(host, base string) (_ Host, ok bool) {
	host = strings.ToLower(host)
	base = strings.TrimSuffix(strings.ToLower(base), ".")
	if base == "" {
		return Host{}, false
	}
	if strings.Contains(host, ":") {
		h, _, err := net.SplitHostPort(host)
		if err != nil {
			return Host{}, false
		}
		host = h
	}
	host = strings.TrimSuffix(host, ".")

	label, found := strings.CutSuffix(host, "."+base)
	if !found || label == "" || strings.Contains(label, ".") {
		return Host{}, false
	}

	h := Host{Slug: label}
	if i := strings.LastIndex(label, artifact.VersionSeparator); i >= 0 {
		digits := label[i+len(artifact.VersionSeparator):]
		if isDigits(digits) {
			if len(digits) > maxVersionDigits || digits[0] == '0' {
				return Host{}, false
			}
			n, err := strconv.Atoi(digits)
			if err != nil {
				return Host{}, false
			}
			h.Slug, h.Version = label[:i], n
		}
	}
	// ValidateSlug rejects any "--" left, so stray separators and
	// non-numeric "--v" suffixes fail here.
	if artifact.ValidateSlug(h.Slug, nil) != nil {
		return Host{}, false
	}
	return h, true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
