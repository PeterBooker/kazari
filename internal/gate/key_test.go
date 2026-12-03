package gate_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/views"
)

// fakeKeys knows the keys of its map and counts what it is asked.
type fakeKeys struct {
	keys  map[string]auth.Principal
	asked int
	err   error
}

func (f *fakeKeys) Authenticate(_ context.Context, token string) (auth.Principal, error) {
	f.asked++
	if f.err != nil {
		return auth.Principal{}, f.err
	}
	p, ok := f.keys[token]
	if !ok {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	return p, nil
}

func keyFixture() (*fixture, *fakeKeys) {
	key := func(scopes []string, slugs ...string) auth.Principal {
		return auth.Principal{Handle: "ci", Role: "member", Source: auth.SourceAPIKey, Scopes: scopes, Slugs: slugs}
	}
	keys := &fakeKeys{keys: map[string]auth.Principal{
		"kzk_read":     key([]string{auth.ScopeRead}),
		"kzk_team":     key([]string{auth.ScopeRead}, "tea*", "other"),
		"kzk_other":    key([]string{auth.ScopeRead}, "other"),
		"kzk_write":    key([]string{auth.ScopeRead, auth.ScopeWrite}),
		"kzk_noread":   key([]string{auth.ScopeShare}),
		"kzk_admin":    {Handle: "boss", Role: "admin", Admin: true, Source: auth.SourceAPIKey, Scopes: []string{auth.ScopeRead}},
		"oauth_access": {Handle: "ci", Source: auth.SourceOAuth, Scopes: []string{auth.ScopeRead}},
	}}
	fx := &fixture{sessions: &fakeSessions{}, links: &fakeLinks{}}
	fx.g = gate.New(fx.sessions, fx.links, gate.Options{SignInURL: signInURL, SignOutURL: signOutURL, Keys: keys,
		Now: func() time.Time { return now }})
	return fx, keys
}

func withKey(token string, more http.Header) http.Header {
	h := http.Header{"Authorization": {"Bearer " + token}}
	maps.Copy(h, more)
	return h
}

func TestAllowWithAKey(t *testing.T) {
	staged := &artifact.Published{Slug: "team", VersionID: 3, VersionNumber: 2, Visibility: artifact.Public, Staged: true}
	tests := []struct {
		name   string
		token  string
		p      *artifact.Published
		host   string
		status int // 0 when the request is let in
		text   string
	}{
		{"read-only key", "kzk_read", team, "team", 0, ""},
		{"on a version host", "kzk_read", team, "team--v1", 0, ""},
		{"a staged version", "kzk_read", staged, "team--v2", 0, ""},
		{"restricted to the page", "kzk_team", team, "team", 0, ""},
		{"restricted to other pages", "kzk_other", team, "team", http.StatusForbidden, "restricted to other pages"},
		{"a key that can write", "kzk_write", team, "team", http.StatusForbidden, "can do more than read"},
		{"a key that cannot read", "kzk_noread", team, "team", http.StatusForbidden, "holds artifacts:read alone"},
		{"an admin's key", "kzk_admin", team, "team", http.StatusForbidden, "can do more than read"},
		{"an OAuth token", "oauth_access", team, "team", http.StatusForbidden, "can do more than read"},
		{"an unknown key", "kzk_gone", team, "team", http.StatusUnauthorized, "not a valid API key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx, _ := keyFixture()
			// A page navigation, which without a key is sent to sign in.
			rec := httptest.NewRecorder()
			a, ok := fx.g.Allow(rec, request(http.MethodGet, "/", withKey(tt.token, navigate)), tt.p, tt.host)
			if tt.status == 0 {
				want := views.Access{Via: views.ViaKey, Handle: "ci"}
				if !ok || rec.Code != http.StatusOK || rec.Body.Len() != 0 || a != want {
					t.Fatalf("Allow = %+v, %v with status %d, want %+v let in and nothing written", a, ok, rec.Code, want)
				}
				if admits, err := fx.g.Admits(request(http.MethodGet, "/sw.js", withKey(tt.token, nil)), tt.p, tt.host); err != nil || !admits {
					t.Errorf("Admits = %v, %v; want true", admits, err)
				}
				return
			}
			if ok || rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.text) {
				t.Fatalf("Allow = %v with status %d %q, want it refused with %d and %q", ok, rec.Code, rec.Body.String(), tt.status, tt.text)
			}
			want := map[string]string{"Cache-Control": "no-store", "Content-Type": "text/plain; charset=utf-8", "X-Robots-Tag": "noindex"}
			got := map[string]string{}
			for k := range want {
				got[k] = rec.Header().Get(k)
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("headers of the refusal (-want +got):\n%s", diff)
			}
			if rec.Header().Get("Location") != "" || len(rec.Result().Cookies()) != 0 {
				t.Errorf("the refusal redirects to %q or sets a cookie; a tool gets neither", rec.Header().Get("Location"))
			}
			if admits, err := fx.g.Admits(request(http.MethodGet, "/sw.js", withKey(tt.token, nil)), tt.p, tt.host); err != nil || admits {
				t.Errorf("Admits = %v, %v; want false", admits, err)
			}
		})
	}
}

// A key in the request decides alone: a sign-in in the same request does
// not rescue a key that is refused.
func TestAllowWithAKeyAndACookie(t *testing.T) {
	fx, _ := keyFixture()
	view := &http.Cookie{Name: "__Host-kazari_view", Value: viewToken}
	if ok, rec := fx.allow(request(http.MethodGet, "/", withKey("kzk_write", nil), view), team, "team"); ok || rec.Code != http.StatusForbidden {
		t.Errorf("a refused key beside a view cookie: ok %v, status %d; want 403", ok, rec.Code)
	}
}

func TestAllowLeavesOtherAuthorizationAlone(t *testing.T) {
	fx, keys := keyFixture()
	for name, value := range map[string]string{"basic": "Basic dXNlcjpwYXNz", "no token": "Bearer ", "one word": "kzk_read"} {
		h := navigate.Clone()
		h.Set("Authorization", value)
		if ok, rec := fx.allow(request(http.MethodGet, "/", h), team, "team"); ok || rec.Code != http.StatusFound {
			t.Errorf("%s: ok %v, status %d; want the redirect to sign in that a request without a key gets", name, ok, rec.Code)
		}
	}
	// A public page asks nothing of a key, good or bad.
	if ok, rec := fx.allow(request(http.MethodGet, "/", withKey("kzk_gone", nil)), public, "demo"); !ok || rec.Code != http.StatusOK {
		t.Errorf("a public page with an unknown key: ok %v, status %d; want it served", ok, rec.Code)
	}
	if keys.asked != 0 {
		t.Errorf("the keys were asked %d times, want 0", keys.asked)
	}

	without := newFixture()
	if ok, rec := without.allow(request(http.MethodGet, "/", withKey("kzk_read", navigate)), team, "team"); ok || rec.Code != http.StatusFound {
		t.Errorf("a gate that takes no keys: ok %v, status %d; want the redirect to sign in", ok, rec.Code)
	}
}

func TestAllowWhenKeysCannotBeChecked(t *testing.T) {
	fx, keys := keyFixture()
	keys.err = errors.New("database down")
	if ok, rec := fx.allow(request(http.MethodGet, "/", withKey("kzk_read", nil)), team, "team"); ok || rec.Code != http.StatusInternalServerError {
		t.Errorf("ok %v, status %d; want 500", ok, rec.Code)
	}
	if _, err := fx.g.Admits(request(http.MethodGet, "/", withKey("kzk_read", nil)), team, "team"); err == nil {
		t.Error("Admits returned no error")
	}
}
