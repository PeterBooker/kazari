package site

import (
	"strings"
	"testing"
)

func TestParseHost(t *testing.T) {
	tests := []struct {
		name   string
		host   string
		base   string
		want   Host
		wantOK bool
	}{
		{"latest", "demo.art.test", "art.test", Host{Slug: "demo"}, true},
		{"version", "demo--v3.art.test", "art.test", Host{Slug: "demo", Version: 3}, true},
		{"large version", "demo--v123456789.art.test", "art.test", Host{Slug: "demo", Version: 123456789}, true},
		{"port", "demo.art.test:8443", "art.test", Host{Slug: "demo"}, true},
		{"version and port", "demo--v12.art.test:80", "art.test", Host{Slug: "demo", Version: 12}, true},
		{"upper case host", "DeMo--V2.ART.Test", "art.test", Host{Slug: "demo", Version: 2}, true},
		{"upper case base", "demo.art.test", "ART.TEST", Host{Slug: "demo"}, true},
		{"trailing dot", "demo.art.test.", "art.test", Host{Slug: "demo"}, true},
		{"hyphenated slug", "my-demo-1--v4.art.test", "art.test", Host{Slug: "my-demo-1", Version: 4}, true},
		{"slug ending in v digits", "nav2.art.test", "art.test", Host{Slug: "nav2"}, true},
		{"reserved label parses", "api.art.test", "art.test", Host{Slug: "api"}, true},
		{"a slug that ends in review", "peer-review.art.test", "art.test", Host{Slug: "peer-review"}, true},
		{"a slug named review", "review.art.test", "art.test", Host{Slug: "review"}, true},

		{"apex", "art.test", "art.test", Host{}, false},
		{"apex with port", "art.test:443", "art.test", Host{}, false},
		{"empty label", ".art.test", "art.test", Host{}, false},
		{"version zero", "demo--v0.art.test", "art.test", Host{}, false},
		{"leading zero", "demo--v03.art.test", "art.test", Host{}, false},
		{"too many digits", "demo--v1234567890.art.test", "art.test", Host{}, false},
		{"non-numeric version", "demo--vx.art.test", "art.test", Host{}, false},
		{"empty version", "demo--v.art.test", "art.test", Host{}, false},
		{"digits then letters", "demo--v1x.art.test", "art.test", Host{}, false},
		{"double hyphen", "de--mo.art.test", "art.test", Host{}, false},
		{"double hyphen with version", "de--mo--v2.art.test", "art.test", Host{}, false},
		{"two versions", "demo--v1--v2.art.test", "art.test", Host{}, false},
		{"version only", "--v2.art.test", "art.test", Host{}, false},
		{"short slug", "ab.art.test", "art.test", Host{}, false},
		{"leading hyphen", "-demo.art.test", "art.test", Host{}, false},
		{"trailing hyphen", "demo-.art.test", "art.test", Host{}, false},
		{"underscore", "de_mo.art.test", "art.test", Host{}, false},
		{"extra label", "a.demo.art.test", "art.test", Host{}, false},
		{"wrong base", "demo.other.test", "art.test", Host{}, false},
		{"base as suffix of label", "demoart.test", "art.test", Host{}, false},
		{"empty base", "demo.art.test", "", Host{}, false},
		{"bad port syntax", "demo.art.test:1:2", "art.test", Host{}, false},
		{"ipv6", "[::1]:8080", "art.test", Host{}, false},
		{"empty host", "", "art.test", Host{}, false},
		{"review after the slug", "demo--review.art.test", "art.test", Host{}, false},
		{"review after the version", "demo--v3--review.art.test", "art.test", Host{}, false},
		{"review before the version", "demo--review--v3.art.test", "art.test", Host{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseHost(tt.host, tt.base)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("ParseHost(%q, %q) = %+v, %v; want %+v, %v", tt.host, tt.base, got, ok, tt.want, tt.wantOK)
			}
			if ok && got.Label()+"."+strings.ToLower(tt.base) != canonicalHost(tt.host) {
				t.Errorf("ParseHost(%q, %q).Label() = %q, which is not the host's own label", tt.host, tt.base, got.Label())
			}
		})
	}
}

// canonicalHost is host in lower case without its port and trailing dot.
func canonicalHost(host string) string {
	host = strings.ToLower(host)
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	return strings.TrimSuffix(host, ".")
}
