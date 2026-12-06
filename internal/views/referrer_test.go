package views_test

import (
	"testing"

	"github.com/PeterBooker/kazari/internal/views"
)

func TestReferrerHost(t *testing.T) {
	tests := []struct {
		referer, want string
	}{
		{"https://news.ycombinator.com/item?id=1", "news.ycombinator.com"},
		{"https://www.Google.com/", "google.com"},
		{"HTTP://Example.org:8080/a#b", "example.org"},
		{"https://user:pw@example.org/", "example.org"},
		{"https://example.org.", "example.org"},
		{"https://example.org", "example.org"},
		{"https://mail.google.com?x", "mail.google.com"},
		{"https://demo.art.test/", ""},
		{"https://art.test/account/", ""},
		{"https://ART.test", ""},
		{"https://notart.test/", "notart.test"},
		{"https://192.0.2.1/", ""},
		{"https://[2001:db8::1]:443/", ""},
		{"android-app://com.slack/", ""},
		{"ftp://example.org/", ""},
		{"https://", ""},
		{"https://exa mple.org/", ""},
		{"https://ex_ample.org/", ""},
		{"https://..example.org/", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := views.ReferrerHost(tt.referer, "art.test"); got != tt.want {
			t.Errorf("ReferrerHost(%q, art.test) = %q, want %q", tt.referer, got, tt.want)
		}
	}
}
