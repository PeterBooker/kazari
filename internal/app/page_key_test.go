package app_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
)

// A read-only key of a member opens a members page on its hosts, as a test
// or a screenshot tool would send it, and a key that can write does not.
func TestKeyOpensAMembersPage(t *testing.T) {
	in := start(t, testConfig(t))
	addr := in.app.Addrs().HTTP
	ctx := t.Context()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	alice := member(t, ctx, admin, addr, "alice")
	for _, slug := range []string{"team-notes", "other-notes"} {
		if _, err := alice.Create(ctx, api.CreateArtifactRequest{Slug: slug, Visibility: "members",
			Files: []api.FileInput{{Path: "index.html", Content: "for members"}}}); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := admin.IssueKey(ctx, "alice", api.IssueKeyRequest{Label: "screenshots", Scopes: []string{"artifacts:read"}, Slugs: []string{"team-*"}})
	if err != nil {
		t.Fatal(err)
	}
	writer, err := admin.IssueKey(ctx, "alice", api.IssueKeyRequest{Label: "deploy", Scopes: []string{"artifacts:read", "artifacts:write"}})
	if err != nil {
		t.Fatal(err)
	}

	hc := client(addr)
	tests := []struct {
		name   string
		url    string
		token  string
		status int
		body   string
	}{
		{"no key", "http://team-notes.localhost/", "", http.StatusUnauthorized, "only open to members"},
		{"the read-only key", "http://team-notes.localhost/", reader.Key, http.StatusOK, "for members"},
		{"on the version host", "http://team-notes--v1.localhost/", reader.Key, http.StatusOK, "for members"},
		{"a page outside its slugs", "http://other-notes.localhost/", reader.Key, http.StatusForbidden, "restricted to other pages"},
		{"a key that can write", "http://team-notes.localhost/", writer.Key, http.StatusForbidden, "can do more than read"},
		{"a key that does not exist", "http://team-notes.localhost/", strings.Replace(reader.Key, reader.APIKey.Prefix, "aaaaaaaa", 1), http.StatusUnauthorized, "not a valid API key"},
	}
	for _, tt := range tests {
		r := do(t, hc, http.MethodGet, tt.url, tt.token, "")
		if r.status != tt.status || !strings.Contains(r.body, tt.body) {
			t.Errorf("%s: %d %q, want %d and %q", tt.name, r.status, truncate(r.body), tt.status, tt.body)
		}
		if tt.status == http.StatusOK && r.header.Get("Cache-Control") != "private, no-cache" {
			t.Errorf("%s: Cache-Control = %q, want private, no-cache", tt.name, r.header.Get("Cache-Control"))
		}
	}

	if err := admin.RevokeKey(ctx, "alice", reader.APIKey.Prefix); err != nil {
		t.Fatal(err)
	}
	if r := do(t, hc, http.MethodGet, "http://team-notes.localhost/", reader.Key, ""); r.status != http.StatusUnauthorized {
		t.Errorf("the key once revoked: %d, want 401", r.status)
	}
}
