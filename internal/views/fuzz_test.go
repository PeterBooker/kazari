package views_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/views"
)

// Classify never panics, is deterministic, and never counts a request without a user agent.
func FuzzClassify(f *testing.F) {
	f.Add("GET", "document", "text/html", "", firefox)
	f.Add("GET", "", "text/html", "prefetch", "Googlebot/2.1")
	f.Add("HEAD", "iframe", "*/*", "", "")
	f.Add("GET", "document", "text/html", "", "Mozilla/5.0 (compatible; ChatGPT-User/1.0)")
	f.Add("GET", "document", "text/html", "", "Mozilla/5.0 Firefox/140.0 PreviewBrowser/1.0")
	f.Fuzz(func(t *testing.T, method, dest, accept, purpose, ua string) {
		r := &http.Request{Method: method, Header: http.Header{}}
		r.Header.Set("Sec-Fetch-Dest", dest)
		r.Header.Set("Accept", accept)
		r.Header.Set("Sec-Purpose", purpose)
		r.Header.Set("User-Agent", ua)
		got := views.Classify(r)
		if again := views.Classify(r); again != got {
			t.Fatalf("Classify gave %q, then %q", got, again)
		}
		if ua == "" && got == views.Counted {
			t.Fatalf("Classify counted a request without a user agent")
		}
	})
}

// ReferrerHost never panics, keeps only a host of this alphabet and length, and finds nothing more in its own answer.
func FuzzReferrerHost(f *testing.F) {
	f.Add("https://www.example.org:8443/path?q#f", "art.test")
	f.Add("http://user@[::1]/", "art.test")
	f.Add("https://demo.art.test/", "art.test")
	f.Fuzz(func(t *testing.T, referer, base string) {
		host := views.ReferrerHost(referer, base)
		if host == "" {
			return
		}
		if len(host) > 253 || strings.ContainsFunc(host, func(r rune) bool {
			return !('a' <= r && r <= 'z' || '0' <= r && r <= '9' || r == '-' || r == '.')
		}) {
			t.Fatalf("ReferrerHost(%q, %q) = %q, not a lower-case host name", referer, base, host)
		}
		if again := views.ReferrerHost("https://"+host+"/", base); again != strings.TrimPrefix(host, "www.") {
			t.Fatalf("ReferrerHost(%q, %q) = %q, but of its own answer %q", referer, base, host, again)
		}
	})
}
