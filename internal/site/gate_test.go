package site

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/views"
)

// fakeGate records its calls; allow decides Allow.
type fakeGate struct {
	mu       sync.Mutex
	allow    bool
	allowed  []string // host of each Allow call
	reserved []string // method host path of each ServeReserved call
	signIns  []string // host and path of each SignIn call
	gateErr  error    // returned by Admits
	// viewer is who Viewer says is asking; zero lets a gated request in as
	// alice when allow is set, and nobody otherwise.
	viewer views.Access
}

func (g *fakeGate) Viewer(*http.Request, *artifact.Published, string) (views.Access, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.viewer.Via != "" || !g.allow {
		return g.viewer, g.gateErr
	}
	return views.Access{Via: views.ViaMember, Handle: "alice"}, g.gateErr
}

func (g *fakeGate) SignIn(w http.ResponseWriter, _ *http.Request, host, path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.signIns = append(g.signIns, host+" "+path)
	w.WriteHeader(http.StatusFound)
}

func (g *fakeGate) Admits(*http.Request, *artifact.Published, string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.allow, g.gateErr
}

func (g *fakeGate) Allow(w http.ResponseWriter, _ *http.Request, p *artifact.Published, host string) (views.Access, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.allowed = append(g.allowed, host)
	if !p.Gated() {
		return views.Access{Via: views.ViaPublic}, true
	}
	if !g.allow {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("gate says no to " + p.Slug))
		return views.Access{}, false
	}
	return views.Access{Via: views.ViaMember, Handle: "alice"}, true
}

func (g *fakeGate) ServeReserved(w http.ResponseWriter, r *http.Request, p *artifact.Published, host string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reserved = append(g.reserved, r.Method+" "+host+" "+r.URL.Path)
	_, _ = w.Write([]byte("reserved for " + p.Slug))
}

// addMembers adds a members artifact "team" with two versions.
func (fx *fixture) addMembers(t *testing.T) {
	t.Helper()
	fx.add(t, "team", 30, 1, nil, []testFile{{"index.html", "text/html", "team v1"}})
	fx.add(t, "team", 31, 2, nil, []testFile{{"index.html", "text/html", "team v2"}, {"404.html", "text/html", "team 404"}})
	for _, p := range fx.res.versions["team"] {
		p.Visibility = artifact.Members
	}
}

// Without a Gate a gated artifact is never served, on any of its hosts.
func TestGatedWithoutGate(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	h := fx.handler(Options{})
	for _, host := range []string{"team.art.test", "team--v1.art.test", "team--v2.art.test"} {
		rec := do(t, h, http.MethodGet, host, "/", nil)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "team v") {
			t.Errorf("%s: status %d, body %q", host, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, h, http.MethodGet, "demo.art.test", "/.kazari/share", nil); rec.Code != http.StatusNotFound {
		t.Errorf("reserved path without a gate: status %d", rec.Code)
	}
}

func TestGatedAsksTheGate(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g})

	for _, tc := range []struct{ host, path string }{
		{"team.art.test", "/"},
		{"team--v1.art.test", "/"},
		{"team.art.test", "/missing"},
		{"team.art.test", "/.kazari"},
	} {
		rec := do(t, h, http.MethodGet, tc.host, tc.path, nil)
		if rec.Code != http.StatusUnauthorized || rec.Body.String() != "gate says no to team" {
			t.Errorf("%s%s denied: status %d, body %q", tc.host, tc.path, rec.Code, rec.Body.String())
		}
	}
	if want := []string{"team", "team--v1", "team", "team"}; !slices.Equal(g.allowed, want) {
		t.Fatalf("Allow hosts = %v, want %v", g.allowed, want)
	}
	// Public artifacts pass the gate too, which counts them and lets them through.
	g.allowed = nil
	if rec := do(t, h, http.MethodGet, "demo.art.test", "/", nil); rec.Code != http.StatusOK || !slices.Equal(g.allowed, []string{"demo"}) {
		t.Fatalf("public artifact: status %d, Allow calls %v", rec.Code, g.allowed)
	}

	g.allow = true
	for _, tc := range []struct{ host, path, body, cache string }{
		{"team.art.test", "/", "team v2", "private, no-cache"},
		{"team--v1.art.test", "/", "team v1", "private, no-cache"},
		{"team.art.test", "/nope", "team 404", "private, no-cache"},
	} {
		rec := do(t, h, http.MethodGet, tc.host, tc.path, nil)
		if rec.Body.String() != tc.body {
			t.Errorf("%s%s: body %q, want %q", tc.host, tc.path, rec.Body.String(), tc.body)
		}
		checkHeaders(t, rec, map[string]string{"Cache-Control": tc.cache, "X-Robots-Tag": "noindex",
			"Cross-Origin-Resource-Policy": "same-origin"})
	}
	// Public pages stay embeddable from anywhere.
	rec := do(t, h, http.MethodGet, "demo.art.test", "/app.js", nil)
	checkHeaders(t, rec, map[string]string{"Cross-Origin-Resource-Policy": ""})
}

// A cross-site opener can see whether a window's browsing context changed,
// so a members host must answer with the same opener policy whatever the
// gate decides and wherever the request ends. The sign-in page has one, so
// a response without it would tell an opener that the visitor has access.
// A staged version of a public page passes the gate like a members page,
// and no shared cache keeps it, while the page's own host stays public.
func TestStagedVersionIsGated(t *testing.T) {
	fx := newFixture(t)
	published := fx.res.latest["demo"]
	fx.add(t, "demo", 50, 3, nil, []testFile{{"index.html", "text/html", "demo v3 staged"}})
	fx.res.versions["demo"][3].Staged = true
	fx.res.latest["demo"] = published

	if rec := do(t, fx.handler(Options{}), http.MethodGet, "demo--v3.art.test", "/", nil); rec.Code != http.StatusNotFound {
		t.Errorf("staged version without a gate: status %d, body %q; want 404", rec.Code, rec.Body.String())
	}

	g := &fakeGate{}
	h := fx.handler(Options{Gate: g})
	rec := do(t, h, http.MethodGet, "demo--v3.art.test", "/", nil)
	if rec.Code != http.StatusUnauthorized || rec.Body.String() != "gate says no to demo" {
		t.Errorf("staged version, gate refuses: status %d, body %q; want 401 from the gate", rec.Code, rec.Body.String())
	}
	checkHeaders(t, rec, map[string]string{"Cross-Origin-Resource-Policy": "same-origin", "Cross-Origin-Opener-Policy": "same-origin"})

	g.allow = true
	for _, tc := range []struct{ host, body, cache string }{
		{"demo--v3.art.test", "demo v3 staged", "private, no-cache"},
		{"demo.art.test", "demo v2 index", "no-cache"},
		{"demo--v2.art.test", "demo v2 index", "public, max-age=31536000, immutable"},
	} {
		rec := do(t, h, http.MethodGet, tc.host, "/", nil)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.body {
			t.Errorf("%s: status %d, body %q; want 200, %q", tc.host, rec.Code, rec.Body.String(), tc.body)
		}
		checkHeaders(t, rec, map[string]string{"Cache-Control": tc.cache})
	}
}

func TestGatedOpenerPolicy(t *testing.T) {
	const coop = "Cross-Origin-Opener-Policy"
	fx := newFixture(t)
	fx.addMembers(t)
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g})

	for _, tc := range []struct {
		name  string
		allow bool
		host  string
		path  string
		code  int
	}{
		{"gate refuses", false, "team.art.test", "/", http.StatusUnauthorized},
		{"gate refuses a version host", false, "team--v1.art.test", "/", http.StatusUnauthorized},
		{"reserved path", false, "team.art.test", "/.kazari/signout", http.StatusOK},
		{"page", true, "team.art.test", "/", http.StatusOK},
		{"version host page", true, "team--v1.art.test", "/", http.StatusOK},
		{"artifact 404.html", true, "team.art.test", "/nope", http.StatusNotFound},
		{"instance 404 page", true, "team--v1.art.test", "/nope", http.StatusNotFound},
		{"path no file can have", true, "team--v1.art.test", "/a%5Cb", http.StatusNotFound},
	} {
		g.allow = tc.allow
		rec := do(t, h, http.MethodGet, tc.host, tc.path, nil)
		if rec.Code != tc.code {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.code)
		}
		if got := rec.Header().Get(coop); got != "same-origin" {
			t.Errorf("%s: %s = %q, want same-origin", tc.name, coop, got)
		}
	}

	// A page that opens another page may need the link between them, so
	// public artifacts, and hosts that do not exist, stay without one.
	for _, tc := range []struct{ host, path string }{
		{"demo.art.test", "/"},
		{"demo.art.test", "/nope"},
		{"demo.art.test", "/.kazari/signout"},
		{"nosuch.art.test", "/"},
	} {
		rec := do(t, h, http.MethodGet, tc.host, tc.path, nil)
		checkHeaders(t, rec, map[string]string{coop: ""})
	}
}

// A sibling page's no-cors request carries the visitor's view cookie, and
// whether the browser hands it the response is visible to the page. So every
// answer on a gated host carries the same policy: a difference between any
// two of them would tell that page whether the visitor has access.
func TestGatedResponsesCarryCORP(t *testing.T) {
	const corp = "Cross-Origin-Resource-Policy"
	fx := newFixture(t)
	fx.addMembers(t)
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g})

	for _, allow := range []bool{false, true} {
		g.allow = allow
		for _, tc := range []struct {
			method, host, path string
			status             int // when admitted; the gate answers 401 otherwise
		}{
			{http.MethodGet, "team--v1.art.test", "/index.html", http.StatusOK},
			{http.MethodGet, "team--v1.art.test", "/nope.bin", http.StatusNotFound}, // no 404.html
			{http.MethodGet, "team--v1.art.test", "/a%5cb", http.StatusNotFound},    // a path cleanPath refuses
			{http.MethodHead, "team--v1.art.test", "/nope.bin", http.StatusNotFound},
			{http.MethodGet, "team--v2.art.test", "/nope.bin", http.StatusNotFound}, // its own 404.html
			{http.MethodGet, "team.art.test", "/nope.bin", http.StatusNotFound},
		} {
			want := tc.status
			if !allow {
				want = http.StatusUnauthorized
			}
			rec := do(t, h, tc.method, tc.host, tc.path, nil)
			if rec.Code != want {
				t.Errorf("allow=%v %s %s%s: status %d, want %d", allow, tc.method, tc.host, tc.path, rec.Code, want)
			}
			if got := rec.Header().Get(corp); got != "same-origin" {
				t.Errorf("allow=%v %s %s%s: %s = %q", allow, tc.method, tc.host, tc.path, corp, got)
			}
		}
	}

	// The gate's reserved paths, and the 404 of an instance with no gate.
	rec := do(t, h, http.MethodGet, "team.art.test", "/.kazari/signout", nil)
	checkHeaders(t, rec, map[string]string{corp: "same-origin"})
	rec = do(t, fx.handler(Options{}), http.MethodGet, "team.art.test", "/", nil)
	checkHeaders(t, rec, map[string]string{corp: "same-origin"})

	// Nothing on a public host depends on the cookie, and its pages stay
	// embeddable from anywhere.
	for _, path := range []string{"/", "/nope.bin", "/a%5cb", "/.kazari/signout"} {
		checkHeaders(t, do(t, h, http.MethodGet, "demo.art.test", path, nil), map[string]string{corp: ""})
	}
}

// A frame, an object or a fetch from a page on another host gets the same
// answer from a gated host whoever the visitor is, before the gate is
// asked; a page loaded into a tab, a request from the host itself and one
// without Fetch Metadata still go to the gate, and a public host answers
// as ever.
func TestGatedHostRefusesEmbeds(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	for _, p := range fx.res.versions["team"] {
		p.Review = true
	}
	fx.res.latest["team"].Review = true
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g, Reviews: &recordedReviews{}})

	embeds := map[string]http.Header{
		"a sibling's frame":   {"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"iframe"}},
		"a sibling's object":  {"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"object"}},
		"a sibling's fetch":   {"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"cors"}, "Sec-Fetch-Dest": {"empty"}},
		"another site's img":  {"Sec-Fetch-Site": {"cross-site"}, "Sec-Fetch-Mode": {"no-cors"}, "Sec-Fetch-Dest": {"image"}},
		"another site's form": {"Sec-Fetch-Site": {"cross-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"frame"}},
	}
	type answer struct {
		Status int
		Header http.Header
		Body   string
	}
	var first *answer
	for _, allow := range []bool{false, true} {
		g.allow = allow
		for name, header := range embeds {
			for _, path := range []string{"/", "/nope.bin", reviewMeRoute, ReviewScriptPath, "/.kazari/signout"} {
				rec := do(t, h, http.MethodGet, "team.art.test", path, header)
				got := answer{rec.Code, rec.Header(), rec.Body.String()}
				if first == nil {
					first = &got
				}
				if diff := cmp.Diff(*first, got); diff != "" {
					t.Errorf("GET %s from %s, allow=%v (-first +got):\n%s", path, name, allow, diff)
				}
			}
		}
	}
	if first.Status != http.StatusForbidden || first.Header.Get("X-Frame-Options") != "DENY" ||
		first.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" || first.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("an embedded request for a gated host = %d %v, want 403 with no framing, no caching and CORP", first.Status, first.Header)
	}
	if len(g.allowed) != 0 || len(g.reserved) != 0 {
		t.Errorf("embedded requests asked the gate: Allow %v, ServeReserved %v", g.allowed, g.reserved)
	}

	g.allow = true
	for name, header := range map[string]http.Header{
		"a tab from a sibling":    {"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}},
		"a tab from another site": {"Sec-Fetch-Site": {"cross-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}},
		"its own frame":           {"Sec-Fetch-Site": {"same-origin"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"iframe"}},
		"no fetch metadata":       nil,
	} {
		if rec := do(t, h, http.MethodGet, "team--v1.art.test", "/", header); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "team v1") {
			t.Errorf("GET team--v1.art.test/ from %s = %d %q, want the page", name, rec.Code, rec.Body.String())
		}
	}
	frame := embeds["a sibling's frame"]
	if rec := do(t, h, http.MethodGet, "demo.art.test", "/", frame); rec.Code != http.StatusOK {
		t.Errorf("GET demo.art.test/ from a sibling's frame = %d, want 200", rec.Code)
	}
}

func TestReservedPaths(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	g := &fakeGate{}
	h := fx.handler(Options{Gate: g})
	for _, tc := range []struct{ method, host, path string }{
		{http.MethodGet, "team.art.test", "/.kazari/callback"},
		{http.MethodGet, "team--v2.art.test", "/.kazari/share"},
		{http.MethodPost, "demo.art.test", "/.kazari/signout"},
	} {
		rec := do(t, h, tc.method, tc.host, tc.path, nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "reserved for ") {
			t.Errorf("%s %s%s: status %d, body %q", tc.method, tc.host, tc.path, rec.Code, rec.Body.String())
		}
	}
	want := []string{"GET team /.kazari/callback", "GET team--v2 /.kazari/share", "POST demo /.kazari/signout"}
	if !slices.Equal(g.reserved, want) {
		t.Fatalf("ServeReserved calls = %v, want %v", g.reserved, want)
	}
	if len(g.allowed) != 0 {
		t.Fatalf("reserved paths asked Allow: %v", g.allowed)
	}
	// Unknown and offline artifacts have no reserved paths, and other
	// paths still take only GET and HEAD.
	for _, tc := range []struct {
		method, host, path string
		status             int
	}{
		{http.MethodGet, "nosuch.art.test", "/.kazari/callback", http.StatusNotFound},
		{http.MethodGet, "unpub.art.test", "/.kazari/share", http.StatusNotFound},
		{http.MethodPost, "demo.art.test", "/", http.StatusMethodNotAllowed},
	} {
		if rec := do(t, h, tc.method, tc.host, tc.path, nil); rec.Code != tc.status {
			t.Errorf("%s %s%s: status %d, want %d", tc.method, tc.host, tc.path, rec.Code, tc.status)
		}
	}
}

// A browser holding a copy of a gated version must ask again, and its
// conditional request is checked like any other: a sign-out or a revoked
// share link reaches pages it has already seen.
func TestGatedVersionRevalidates(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	g := &fakeGate{allow: true}
	h := fx.handler(Options{Gate: g})
	etag := `"` + fx.hash("team", 1, "index.html") + `"`
	rec := do(t, h, http.MethodGet, "team--v1.art.test", "/", http.Header{"If-None-Match": {etag}})
	if rec.Code != http.StatusNotModified || rec.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("allowed: status %d, Cache-Control %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	g.allow = false
	if rec := do(t, h, http.MethodGet, "team--v1.art.test", "/", http.Header{"If-None-Match": {etag}}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("denied: status %d, want the gate's answer", rec.Code)
	}
}
