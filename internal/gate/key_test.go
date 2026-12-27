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
	"github.com/PeterBooker/kazari/internal/user"
)

type fakeKeys struct {
	keys  map[string]auth.Principal
	asked int
	err   error
}

func (f *fakeKeys) Recognize(token string) (string, bool) {
	_, _, ok := user.ParseKey(token)
	return auth.SourceAPIKey, ok
}

func keyNamed(letter string) string {
	return user.KeyPrefix + strings.Repeat(letter, user.PrefixLen) + "_" + strings.Repeat(letter, user.SecretLen)
}

var (
	kRead, kTeam, kExact, kOther = keyNamed("r"), keyNamed("t"), keyNamed("e"), keyNamed("o")
	kWrite, kNoRead, kDemoted    = keyNamed("w"), keyNamed("n"), keyNamed("d")
	kAdmin, kOAuth, kGone        = keyNamed("a"), keyNamed("u"), keyNamed("g")
)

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
		return auth.Principal{Handle: "ci", Role: "member", Source: auth.SourceAPIKey, Scopes: scopes, KeyScopes: scopes, Slugs: slugs}
	}
	keys := &fakeKeys{keys: map[string]auth.Principal{
		kRead:   key([]string{auth.ScopeRead}),
		kTeam:   key([]string{auth.ScopeRead}, "tea*", "other"),
		kExact:  key([]string{auth.ScopeRead}, "team"),
		kOther:  key([]string{auth.ScopeRead}, "other", "team--v1"),
		kWrite:  key([]string{auth.ScopeRead, auth.ScopeWrite}),
		kNoRead: key([]string{auth.ScopeShare}),
		// Issued with admin to an admin who is a member now: it reads
		// today and would do everything again tomorrow.
		kDemoted: {Handle: "ci", Role: "member", Source: auth.SourceAPIKey, Scopes: []string{auth.ScopeRead},
			KeyScopes: []string{auth.ScopeRead, auth.ScopeAdmin}},
		kAdmin: {Handle: "boss", Role: "admin", Admin: true, Source: auth.SourceAPIKey,
			Scopes: []string{auth.ScopeRead, auth.ScopeAdmin}, KeyScopes: []string{auth.ScopeRead, auth.ScopeAdmin}},
		kOAuth: {Handle: "ci", Source: auth.SourceOAuth, Scopes: []string{auth.ScopeRead}},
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

// A key reads a page under review as it reads any other: the gate says it
// came with a key, and who writes comments is the page's to decide.
func TestPageUnderReviewWithAKey(t *testing.T) {
	for _, tt := range []struct {
		name string
		p    *artifact.Published
		want gate.Access
	}{
		{"a members page", &artifact.Published{Slug: "team", VersionID: 1, VersionNumber: 1, Visibility: artifact.Members, Review: true},
			gate.Access{Via: gate.ViaKey, Handle: "ci"}},
		{"a public page", &artifact.Published{Slug: "team", VersionID: 1, VersionNumber: 1, Visibility: artifact.Public, Review: true},
			gate.Access{Via: gate.ViaPublic}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx, _ := keyFixture()
			rec := httptest.NewRecorder()
			a, ok := fx.g.Allow(rec, request(http.MethodGet, "/", withKey(kRead, navigate)), tt.p, "team")
			if !ok || a != tt.want || rec.Code != http.StatusOK || rec.Body.Len() != 0 {
				t.Errorf("Allow with a read-only key = %+v, %v with status %d %q; want %+v let in and nothing written",
					a, ok, rec.Code, rec.Body.String(), tt.want)
			}
			if admits, err := fx.g.Admits(request(http.MethodGet, "/sw.js", withKey(kRead, nil)), tt.p, "team"); err != nil || !admits {
				t.Errorf("Admits with a read-only key = %v, %v; want true", admits, err)
			}
			ok, rec = fx.allow(request(http.MethodGet, "/", withKey(kWrite, navigate)), tt.p, "team")
			if refused := tt.p.Visibility == artifact.Members; ok == refused || (refused && !strings.Contains(rec.Body.String(), "can do more than read")) {
				t.Errorf("Allow with a key that can write: let in %v with status %d %q; want refused %v, as on any page", ok, rec.Code, rec.Body.String(), refused)
			}
		})
	}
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
		{"read-only key", kRead, team, "team", 0, ""},
		{"on a version host", kRead, team, "team--v1", 0, ""},
		{"a staged version", kRead, staged, "team--v2", 0, ""},
		{"restricted to the page by a prefix", kTeam, team, "team", 0, ""},
		{"restricted to the page by its slug, on a version host", kExact, team, "team--v1", 0, ""},
		{"restricted to other pages", kOther, team, "team--v1", http.StatusForbidden, "restricted to other pages"},
		{"a key that can write", kWrite, team, "team", http.StatusForbidden, "can do more than read"},
		{"a key that cannot read", kNoRead, team, "team", http.StatusForbidden, "holds artifacts:read alone"},
		{"an admin's key", kAdmin, team, "team", http.StatusForbidden, "can do more than read"},
		{"a key issued with more than its owner may do now", kDemoted, team, "team", http.StatusForbidden, "can do more than read"},
		{"a credential that is no key", kOAuth, team, "team", http.StatusForbidden, "can do more than read"},
		{"an unknown key", kGone, team, "team", http.StatusUnauthorized, "not a valid API key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx, _ := keyFixture()
			// A page navigation, which without a key is sent to sign in.
			rec := httptest.NewRecorder()
			a, ok := fx.g.Allow(rec, request(http.MethodGet, "/", withKey(tt.token, navigate)), tt.p, tt.host)
			if tt.status == 0 {
				want := gate.Access{Via: gate.ViaKey, Handle: "ci"}
				if !ok || rec.Code != http.StatusOK || rec.Body.Len() != 0 || a != want {
					t.Errorf("Allow = %+v, %v with status %d, want %+v let in and nothing written", a, ok, rec.Code, want)
				}
				if admits, err := fx.g.Admits(request(http.MethodGet, "/sw.js", withKey(tt.token, nil)), tt.p, tt.host); err != nil || !admits {
					t.Errorf("Admits = %v, %v; want true", admits, err)
				}
				return
			}
			if ok || rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.text) {
				t.Errorf("Allow = %v with status %d %q, want it refused with %d and %q", ok, rec.Code, rec.Body.String(), tt.status, tt.text)
			}
			if head := httptest.NewRecorder(); true {
				fx.g.Allow(head, request(http.MethodHead, "/", withKey(tt.token, nil)), tt.p, tt.host)
				if head.Code != tt.status || head.Body.Len() != 0 {
					t.Errorf("HEAD: status %d with %d bytes, want %d and none", head.Code, head.Body.Len(), tt.status)
				}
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
	if ok, rec := fx.allow(request(http.MethodGet, "/", withKey(kWrite, nil), view), team, "team"); ok || rec.Code != http.StatusForbidden {
		t.Errorf("a refused key beside a view cookie: ok %v, status %d; want 403", ok, rec.Code)
	}
}

func TestAllowLeavesOtherAuthorizationAlone(t *testing.T) {
	fx, keys := keyFixture()
	// What a proxy in front may add for its own sign-in is no key.
	others := map[string]string{"basic": "Basic dXNlcjpwYXNz", "no token": "Bearer ", "one word": kRead,
		"a proxy's token": "Bearer eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.c2ln", "a key cut short": "Bearer " + kRead[:20]}
	view := &http.Cookie{Name: "__Host-kazari_view", Value: viewToken}
	for name, value := range others {
		h := navigate.Clone()
		h.Set("Authorization", value)
		if ok, rec := fx.allow(request(http.MethodGet, "/", h), team, "team"); ok || rec.Code != http.StatusFound {
			t.Errorf("%s: ok %v, status %d; want the redirect to sign in that a request without a key gets", name, ok, rec.Code)
		}
		if ok, rec := fx.allow(request(http.MethodGet, "/", h, view), team, "team"); !ok || rec.Code != http.StatusOK {
			t.Errorf("%s, signed in: ok %v, status %d; want the view cookie to open the page as it did", name, ok, rec.Code)
		}
	}
	// A public page asks nothing of a key, good or bad.
	if ok, rec := fx.allow(request(http.MethodGet, "/", withKey(kGone, nil)), public, "demo"); !ok || rec.Code != http.StatusOK {
		t.Errorf("a public page with an unknown key: ok %v, status %d; want it served", ok, rec.Code)
	}
	if keys.asked != 0 {
		t.Errorf("the keys were asked %d times, want 0", keys.asked)
	}

	without := newFixture()
	if ok, rec := without.allow(request(http.MethodGet, "/", withKey(kRead, navigate)), team, "team"); ok || rec.Code != http.StatusFound {
		t.Errorf("a gate that takes no keys: ok %v, status %d; want the redirect to sign in", ok, rec.Code)
	}
}

func TestAllowWhenKeysCannotBeChecked(t *testing.T) {
	fx, keys := keyFixture()
	keys.err = errors.New("database down")
	if ok, rec := fx.allow(request(http.MethodGet, "/", withKey(kRead, nil)), team, "team"); ok || rec.Code != http.StatusInternalServerError {
		t.Errorf("ok %v, status %d; want 500", ok, rec.Code)
	}
	if _, err := fx.g.Admits(request(http.MethodGet, "/", withKey(kRead, nil)), team, "team"); err == nil {
		t.Error("Admits returned no error")
	}
}

// A read key opens a private page only for its owner or an admin.
func TestAllowPrivateWithAKey(t *testing.T) {
	for _, tt := range []struct {
		name, key, owner string
		want             bool
	}{
		{"the owner's key", kRead, "ci", true},
		{"another member's key", kRead, "alice", false},
		{"an admin's key", kAdmin, "alice", false}, // it can do more than read
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx, _ := keyFixture()
			p := &artifact.Published{Slug: "team", VersionID: 1, VersionNumber: 1, Visibility: artifact.Private, Owner: tt.owner}
			r := request(http.MethodGet, "/", http.Header{"Authorization": {"Bearer " + tt.key}})
			ok, rec := fx.allow(r, p, "team")
			if ok != tt.want {
				t.Errorf("Allow(private page of %s) = %t (status %d %q), want %t", tt.owner, ok, rec.Code, rec.Body, tt.want)
			}
		})
	}
}
