package app_test

import (
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/publisher/publishertest"
)

// A CI job of a repository an admin named gets a key for its OIDC token,
// with no credential, and the key publishes the publisher's slugs alone.
func TestCIJobPublishesWithoutAStoredKey(t *testing.T) {
	issuer := publishertest.New(t)
	cfg := testConfig(t)
	in := startWith(t, cfg, app.Options{OIDCClient: issuer.Client()})
	addr := in.app.Addrs().HTTP
	ctx := t.Context()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	member(t, ctx, admin, addr, "ci")

	p, err := admin.AddPublisher(ctx, api.AddPublisherRequest{Issuer: issuer.URL, Repository: "acme/site", Handle: "ci",
		Slugs: []string{"site-pr-*"}, TTL: "30m"})
	if err != nil {
		t.Fatalf("AddPublisher: %v", err)
	}
	listed, err := admin.ListPublishers(ctx)
	if err != nil || len(listed) != 1 || listed[0].ID != p.ID || listed[0].TTL != "30m" {
		t.Fatalf("ListPublishers = %+v, %v; want the one added", listed, err)
	}

	job := apiclient.New("http://api.localhost", "", apiclient.Options{HTTP: client(addr)})
	audience := strings.TrimSuffix(cfg.ExternalURL("api"), "/")
	claims := map[string]any{"repository": "acme/site", "repository_id": "4242", "run_id": "77"}
	if _, err := job.CIKey(ctx, issuer.Token(t, in.clock.Now(), "https://api.other.test", claims)); err == nil ||
		!strings.Contains(err.Error(), "unauthorized") {
		t.Errorf("CIKey with a token for another audience: err = %v, want unauthorized", err)
	}
	issued, err := job.CIKey(ctx, issuer.Token(t, in.clock.Now(), audience, claims))
	if err != nil {
		t.Fatalf("CIKey: %v", err)
	}
	if issued.APIKey.Label != "CI acme/site run 77" || issued.APIKey.ExpiresAt == nil {
		t.Errorf("CIKey issued %+v, want a key labelled with the run that expires", issued.APIKey)
	}

	withKey := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: client(addr)})
	page := []api.FileInput{{Path: "index.html", Content: "preview"}}
	if _, err := withKey.Create(ctx, api.CreateArtifactRequest{Slug: "site-pr-7", Files: page}); err != nil {
		t.Errorf("Create of a slug the publisher names: %v", err)
	}
	if _, err := withKey.Create(ctx, api.CreateArtifactRequest{Slug: "other-page", Files: page}); err == nil ||
		!strings.Contains(err.Error(), "forbidden") {
		t.Errorf("Create of another slug: err = %v, want forbidden", err)
	}

	if err := admin.RemovePublisher(ctx, p.ID); err != nil {
		t.Fatalf("RemovePublisher: %v", err)
	}
	if _, err := job.CIKey(ctx, issuer.Token(t, in.clock.Now(), audience, claims)); err == nil {
		t.Error("CIKey after the publisher was removed gave a key")
	}
	events, err := admin.Audit(ctx, apiclient.AuditParams{Actions: []string{"publisher."}})
	if err != nil || len(events.Events) != 2 {
		t.Errorf("Audit of publisher events = %+v, %v; want the add and the remove", events, err)
	}
}
