package app_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/config"
)

// Pages on other hosts see the same of a members page in a real browser
// whoever the visitor is: a stranger, the guest of a read-only link, the
// guest of a comment link and the guest of a revoked link. A form that a
// page on another site submits to it with no click lands on the members
// host every time, and a sibling artifact's frames, objects, images and
// scripts load its addresses with the same events. A link followed with a
// click still goes on to sign in. The instance sends no policy of its own,
// so the sibling may embed objects.
func TestChromiumGateCrossSite(t *testing.T) {
	command := strings.Fields(os.Getenv(chromiumEnv))
	if len(command) == 0 {
		t.Skipf("%s is not set; set it to a Chromium or Chrome command to run the browser test", chromiumEnv)
	}

	port := freePort(t)
	cfg := config.Local()
	cfg.DataDir = t.TempDir()
	cfg.Listen.HTTP = "127.0.0.1:" + strconv.Itoa(port)
	cfg.ExternalPort = port
	cfg.Admin.UpdateCheck = false
	cfg.Serve.CSP = ""
	in := startWith(t, cfg, app.Options{})
	ctx := t.Context()

	local := apiclient.New("http://kazari", "", apiclient.Options{HTTP: socketClient(in.app.Addrs().Socket)})
	if _, err := local.CreateUser(ctx, api.CreateUserRequest{Handle: "peter"}); err != nil {
		t.Fatal(err)
	}
	issued, err := local.IssueKey(ctx, "peter", api.IssueKeyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	user := apiclient.New("http://api.kazari.localhost:"+strconv.Itoa(port), issued.Key, apiclient.Options{HTTP: client(in.app.Addrs().HTTP)})
	members := "http://plans.kazari.localhost:" + strconv.Itoa(port)
	sibling := "http://spy.kazari.localhost:" + strconv.Itoa(port)
	signInHost := "mcp.kazari.localhost:" + strconv.Itoa(port)
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "plans", Visibility: "members", Review: true,
		Files: []api.FileInput{{Path: "index.html", Content: reviewedPage}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := user.Create(ctx, api.CreateArtifactRequest{Slug: "spy",
		Files: []api.FileInput{{Path: "index.html", Content: embedProbe(members)}}}); err != nil {
		t.Fatal(err)
	}
	readOnly, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Label: "Read"})
	if err != nil {
		t.Fatal(err)
	}
	commenting, err := user.CreateShareLink(ctx, "plans", api.ShareLinkRequest{Label: "Comment", Comment: true})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var violations []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/report":
			mu.Lock()
			violations = append(violations, r.URL.Query().Get("d"))
			mu.Unlock()
		case "/form":
			fmt.Fprint(w, formProbe(members))
		case "/link":
			fmt.Fprintf(w, `<!doctype html><title>Chat</title><link rel="icon" href="data:,"><a href="%s/">Plans</a>`, members)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(other.Close)
	reported := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := violations
		violations = nil
		return out
	}

	c := startChromium(t, command)
	type seen struct {
		Violations []string
		Embeds     map[string]string
	}
	observe := func(state string) seen {
		t.Helper()
		c.open(other.URL + "/form")
		c.wait(state+": the form's page load on the members host, or a refusal",
			`(location.origin === `+quote(members)+` && document.readyState === "complete") || window.violated === true`)
		o := seen{Violations: reported()}
		c.open(sibling + "/")
		c.wait(state+": the sibling's probes", `window.done === true`)
		if err := c.eval(`window.results`, &o.Embeds); err != nil {
			t.Fatal(err)
		}
		return o
	}

	stranger := observe("a stranger")
	if len(stranger.Violations) != 0 {
		t.Errorf("a form submitted to %s from another site for a stranger reported CSP violations %q, want none", members, stranger.Violations)
	}
	c.open(readOnly.URL)
	c.wait("the page through the read-only link", `location.origin === `+quote(members)+` && `+heading("Plans"))
	guest := observe("the guest of a read-only link")
	c.open(commenting.URL)
	c.wait("the page through the comment link", `location.origin === `+quote(members)+` && `+heading("Plans"))
	commenter := observe("the guest of a comment link")
	if err := user.RevokeShareLink(ctx, "plans", commenting.ShareLink.Prefix); err != nil {
		t.Fatal(err)
	}
	revoked := observe("the guest of a revoked link")

	for _, tc := range []struct {
		name string
		got  seen
	}{{"read-only guest", guest}, {"commenting guest", commenter}, {"revoked guest", revoked}} {
		if diff := cmp.Diff(stranger, tc.got); diff != "" {
			t.Errorf("what pages on other hosts see for a %s differs from a stranger's (-stranger +%s):\n%s", tc.name, tc.name, diff)
		}
	}

	c.open(other.URL + "/link")
	c.wait("the chat page", `!!document.querySelector("a")`)
	if err := c.call("Runtime.evaluate", map[string]any{"expression": `document.querySelector("a").click()`, "userGesture": true}, nil); err != nil {
		t.Fatal(err)
	}
	c.wait("the sign-in page after a click from another site", `location.host === `+quote(signInHost)+` && location.pathname === "/oauth/signin"`)
}

// formProbe submits a GET form to members under a policy whose form-action
// names that origin alone, and reports a violation to its own server.
func formProbe(members string) string {
	return `<!doctype html><meta http-equiv="Content-Security-Policy" content="form-action ` + members + `">
<title>Form</title><link rel="icon" href="data:,">
<form id="f" method="get" action="` + members + `/"></form>
<script>
document.addEventListener("securitypolicyviolation", (e) => { window.violated = true; fetch("/report?d=" + encodeURIComponent(e.effectiveDirective)); });
document.getElementById("f").submit();
</script>`
}

// embedProbe loads addresses of members into frames, objects, images and
// scripts, and records the first event of each, the resource timing the
// page is given and how many frames each frame holds.
func embedProbe(members string) string {
	return `<!doctype html><html lang="en"><title>Spy</title><link rel="icon" href="data:,"><body><script>
const target = ` + quote(members) + `;
window.results = {};
const paths = ["/", "/.kazari/review/me", "/missing.png"];
const kinds = ["object", "iframe", "img", "script"];
let pending = paths.length * kinds.length;
const finish = () => {
  for (const e of performance.getEntriesByType("resource")) {
    if (e.name.startsWith(target)) results["timing " + e.initiatorType + " " + e.name.slice(target.length)] = e.responseStatus + " " + e.transferSize + " " + e.decodedBodySize;
  }
  document.querySelectorAll("iframe").forEach((f) => { results["frames " + f.src.slice(target.length)] = String(f.contentWindow.length); });
  window.done = true;
};
for (const path of paths) {
  for (const kind of kinds) {
    const el = document.createElement(kind);
    const key = kind + " " + path;
    const done = (what) => { if (!(key in results)) { results[key] = what; if (--pending === 0) finish(); } };
    el.addEventListener("load", () => done("load"));
    el.addEventListener("error", () => done("error"));
    if (kind === "object") el.data = target + path; else el.src = target + path;
    document.body.append(el);
  }
}
</script></body></html>`
}
