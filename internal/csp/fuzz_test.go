package csp_test

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/csp"
)

func FuzzParse(f *testing.F) {
	for _, p := range []string{
		"default-src 'self'; img-src https:; img-src 'none'; frame-ancestors",
		"default-src 'self'; script-src 'self' https://cdnjs.cloudflare.com; style-src 'self' https://fonts.googleapis.com; " +
			"font-src 'self' https://fonts.gstatic.com; img-src 'self' data: https:",
		"IMG-SRC https://*.jsdelivr.net https://x.test:8443 https://p.test:* cdnjs.cloudflare.com *",
		";;  ; default-src\t'none' ;", "",
	} {
		f.Add(p, "https://cdn.jsdelivr.net")
	}
	f.Add("img-src https://x.test:8443", "https://x.test:8443")
	f.Add("img-src x.test", "not a url")
	f.Fuzz(func(t *testing.T, policy, origin string) {
		got := csp.Parse(policy)
		var b strings.Builder
		for _, name := range slices.Sorted(maps.Keys(got)) {
			if name == "" || name != strings.ToLower(name) || strings.ContainsAny(name, "; \t\n\r\v\f") {
				t.Errorf("Parse(%q) has the directive %q, want a lower-case name", policy, name)
			}
			for _, src := range got[name] {
				if src == "" || strings.ContainsAny(src, "; \t\n\r\v\f") {
					t.Errorf("Parse(%q)[%q] holds the source %q", policy, name, src)
				}
			}
			b.WriteString(name + " " + strings.Join(got[name], " ") + "; ")
		}
		if diff := cmp.Diff(got, csp.Parse(b.String())); diff != "" {
			t.Errorf("Parse(%q) differs from Parse(%q) (-want +got):\n%s", b.String(), policy, diff)
		}
		// A repeated directive is ignored.
		if diff := cmp.Diff(got, csp.Parse(policy+";"+policy)); diff != "" {
			t.Errorf("Parse(%q) twice over (-want +got):\n%s", policy, diff)
		}

		for name := range got {
			src, ok := csp.Sources(got, name)
			if !ok {
				t.Errorf("Sources(Parse(%q), %q) not found", policy, name)
			}
			allowed := csp.HostAllowed(src, origin)
			classes := !slices.ContainsFunc(src, func(s string) bool {
				return s != "*" && !strings.HasPrefix(s, "'") && !strings.HasSuffix(s, ":")
			})
			if allowed && classes {
				t.Errorf("HostAllowed(%q, %q) = true, want false without a host source", src, origin)
			}
		}
	})
}

func FuzzMerge(f *testing.F) {
	f.Add("default-src 'self'; script-src 'self'; frame-ancestors 'none'", "script-src https://cdn.test; frame-src https://y.test")
	f.Add("default-src 'none'", "img-src * data:; frame-ancestors *")
	f.Add("", "IMG-SRC https://x.test;;")
	f.Fuzz(func(t *testing.T, policy, add string) {
		got := csp.Merge(policy, add)
		if again := csp.Merge(got, add); again != got {
			t.Errorf("Merge(Merge(%q, %q)) = %q, want %q", policy, add, again, got)
		}
		before, after := csp.Parse(policy), csp.Parse(got)
		for name, src := range before {
			if name == "frame-ancestors" || name == "base-uri" || name == "form-action" || name == "sandbox" {
				if diff := cmp.Diff(src, after[name]); diff != "" {
					t.Errorf("Merge(%q, %q) changed %s (-want +got):\n%s", policy, add, name, diff)
				}
			}
		}
	})
}

// A policy with 'self' added lets the page's own origin serve scripts,
// styles and fetches, takes nothing away, and adding twice adds nothing.
func FuzzAddSelf(f *testing.F) {
	f.Add("default-src 'self'; script-src 'self'; frame-ancestors 'none'")
	f.Add("default-src 'none'")
	f.Add("script-src https://cdn.test; STYLE-SRC 'none'; connect-src *")
	f.Add("")
	f.Add(";; img-src data:")
	f.Fuzz(func(t *testing.T, policy string) {
		dirs := []string{"script-src", "style-src", "connect-src"}
		got := csp.AddSelf(policy, dirs...)
		if again := csp.AddSelf(got, dirs...); again != got {
			t.Errorf("AddSelf(AddSelf(%q)) = %q, want %q", policy, again, got)
		}
		before, after := csp.Parse(policy), csp.Parse(got)
		for _, d := range dirs {
			src, restricted := csp.Sources(after, d)
			if restricted && !csp.Allows(src, "https://demo--review.art.test/.kazari/review.js") &&
				!slices.ContainsFunc(src, func(s string) bool { return strings.EqualFold(s, "'self'") }) {
				t.Errorf("AddSelf(%q) = %q, whose %s lets the page's own origin serve nothing", policy, got, d)
			}
		}
		for name, src := range before {
			for _, s := range src {
				if strings.EqualFold(s, "'none'") {
					continue
				}
				if !slices.Contains(after[name], s) {
					t.Errorf("AddSelf(%q) = %q, which lost %s from %s", policy, got, s, name)
				}
			}
		}
	})
}

// hostSource is the host-source of CSP3, which ValidateAddition must not
// accept with "*" as the host.
var hostSource = regexp.MustCompile(`^(?:[a-z][a-z0-9+.-]*://)?(\*|(?:\*\.)?[a-z0-9-]+(?:\.[a-z0-9-]+)*\.?)(?::(?:[0-9]+|\*))?(?:/.*)?$`)

func matchesEveryHost(src string) bool {
	src = strings.ToLower(src)
	switch src {
	case "http:", "https:", "ws:", "wss:":
		return true
	}
	m := hostSource.FindStringSubmatch(src)
	return m != nil && m[1] == "*"
}

func FuzzValidateAddition(f *testing.F) {
	f.Add("default-src 'self'; img-src 'self'", "img-src https://cdn.test *.example.com data:")
	f.Add("img-src 'self'", "img-src https://* wss://*:443 *:* https:")
	f.Add("", "SCRIPT-SRC HTTPS://*/X.JS; frame-src //* https:*")
	f.Fuzz(func(t *testing.T, policy, add string) {
		if csp.ValidateAddition(add) == nil {
			for name, src := range csp.Parse(add) {
				for _, s := range src {
					if matchesEveryHost(s) {
						t.Errorf("ValidateAddition(%q) accepted %s %s, which matches every host", add, name, s)
					}
				}
			}
		}
		merged := csp.Merge(policy, add)
		before, after := csp.Parse(policy), csp.Parse(merged)
		for name, src := range after {
			had, ok := before[name]
			if !ok {
				had = before["default-src"]
			}
			for _, s := range src {
				if !slices.Contains(had, s) && matchesEveryHost(s) {
					t.Errorf("Merge(%q, %q) added %s %s, which matches every host", policy, add, name, s)
				}
			}
		}
	})
}

func FuzzAddFrameAncestors(f *testing.F) {
	for _, list := range []string{
		"https://intranet.example.com", "https://*.example.org http://localhost:3000 'self'", "*", "https://*",
		"https://a.example; script-src *", "'none'", "", "https://a.example,https://b.example", "https://a.example/\r\nX: y",
	} {
		f.Add("default-src 'self'; frame-ancestors 'none'", list)
		f.Add("frame-ancestors 'self' https://claude.ai; img-src *", list)
		f.Add("default-src 'self'", list)
	}
	f.Fuzz(func(t *testing.T, policy, list string) {
		got := csp.AddFrameAncestors(policy, list)
		before, after := csp.Parse(policy), csp.Parse(got)
		had, has := before["frame-ancestors"], after["frame-ancestors"]
		if csp.ValidateFrameAncestors(list) != nil || len(strings.Fields(list)) == 0 || before["frame-ancestors"] == nil {
			if got != policy {
				t.Errorf("AddFrameAncestors(%q, %q) = %q, want the policy as it is", policy, list, got)
			}
			return
		}
		delete(before, "frame-ancestors")
		delete(after, "frame-ancestors")
		if diff := cmp.Diff(before, after); diff != "" {
			t.Errorf("AddFrameAncestors(%q, %q) changed another directive (-before +after):\n%s", policy, list, diff)
		}
		for _, s := range has {
			if slices.Contains(had, s) {
				continue
			}
			if !slices.Contains(strings.Fields(list), s) {
				t.Errorf("AddFrameAncestors(%q, %q) = %q, where %q is from neither", policy, list, got, s)
			}
			if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-.:/*'") != "" {
				t.Errorf("AddFrameAncestors(%q, %q) = %q, where %q holds more than an origin's characters", policy, list, got, s)
			}
			lower := strings.ToLower(s)
			if lower != "'self'" && (!strings.Contains(lower, "://") || strings.HasSuffix(lower, "://*") || strings.Contains(lower, "://*:")) {
				t.Errorf("AddFrameAncestors(%q, %q) = %q, where %q is no one site", policy, list, got, s)
			}
		}
		if again := csp.AddFrameAncestors(got, list); again != got {
			t.Errorf("AddFrameAncestors twice = %q, then %q", got, again)
		}
	})
}
