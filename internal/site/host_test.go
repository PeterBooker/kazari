package site

import (
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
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
		{"review", "demo--review.art.test", "art.test", Host{Slug: "demo", Review: true}, true},
		{"review of a version", "demo--v3--review.art.test", "art.test", Host{Slug: "demo", Version: 3, Review: true}, true},
		{"review, upper case and port", "Demo--V12--Review.art.test:8443", "art.test", Host{Slug: "demo", Version: 12, Review: true}, true},
		{"review of a hyphenated slug", "my-demo-1--review.art.test", "art.test", Host{Slug: "my-demo-1", Review: true}, true},
		{"a slug that ends in review", "peer-review.art.test", "art.test", Host{Slug: "peer-review"}, true},
		{"a slug named review", "review.art.test", "art.test", Host{Slug: "review"}, true},
		{"review of a slug named review", "review--review.art.test", "art.test", Host{Slug: "review", Review: true}, true},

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
		{"review twice", "demo--review--review.art.test", "art.test", Host{}, false},
		{"review before the version", "demo--review--v3.art.test", "art.test", Host{}, false},
		{"review only", "--review.art.test", "art.test", Host{}, false},
		{"review of a version only", "--v3--review.art.test", "art.test", Host{}, false},
		{"review of version zero", "demo--v0--review.art.test", "art.test", Host{}, false},
		{"review of a short slug", "ab--review.art.test", "art.test", Host{}, false},
		{"review with one hyphen", "demo-review--v2-review.art.test", "art.test", Host{}, false},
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

func TestReviewLabel(t *testing.T) {
	long := strings.Repeat("a", 55)
	for _, tt := range []struct {
		slug    string
		version int
		want    string
		wantOK  bool
	}{
		{"demo", 0, "demo--review", true},
		{"demo", 12, "demo--v12--review", true},
		{long, 0, long + "--review", true},
		{long + "a", 0, long + "a--review", false},
		{long, 1, long + "--v1--review", false},
		{strings.Repeat("a", 50), 12, strings.Repeat("a", 50) + "--v12--review", true},
		{strings.Repeat("a", 50), 123, strings.Repeat("a", 50) + "--v123--review", false},
	} {
		got, ok := artifact.ReviewLabel(tt.slug, tt.version)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("ReviewLabel(%d characters, %d) = %q, %v; want %q, %v", len(tt.slug), tt.version, got, ok, tt.want, tt.wantOK)
		}
	}
}
