package dashboard_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/dashboard"
	"github.com/PeterBooker/kazari/internal/user"
)

func TestRegisteredPages(t *testing.T) {
	features := &dashboard.Registry{}
	features.AddPages(dashboard.Page{Pattern: "GET /feature", Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "the feature's page")
	})})
	features.AddNav(dashboard.Destination{Label: "Feature", Href: "/feature"})
	e := newEnv(t, func(d *dashboard.Deps, _ *dashboard.Options) { d.Features = features })

	if r := e.browser().navigate("/feature"); r.StatusCode != http.StatusFound || !strings.HasPrefix(r.Header.Get("Location"), e.signIn.URL) {
		t.Errorf("a registered page without a session: status %d to %q, want the sign-in", r.StatusCode, r.Header.Get("Location"))
	}
	e.person("boss", user.RoleAdmin)
	b := e.signedIn("boss")
	if r := b.get("/feature"); r.StatusCode != http.StatusOK || r.body != "the feature's page" {
		t.Errorf("GET /feature = %d %q, want 200 and the feature's page", r.StatusCode, r.body)
	}
	if r := b.get("/"); !strings.Contains(r.body, `href="/feature"`) {
		t.Errorf("the overview's navigation lacks the registered destination:\n%s", r.body)
	}
}
