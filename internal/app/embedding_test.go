package app_test

import (
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
)

// serve.allow_embedding reaches the publish, the page host and the tool
// descriptions; without it the key is refused.
func TestAllowEmbeddingIsWired(t *testing.T) {
	const site = "https://intranet.example.com"
	req := api.CreateArtifactRequest{Slug: "framed", Metadata: map[string]string{"kazari.frame_ancestors": site},
		Files: []api.FileInput{{Path: "index.html", Content: "page"}}}

	cfg := testConfig(t)
	cfg.Serve.AllowEmbedding = true
	in := start(t, cfg)
	addr := in.app.Addrs().HTTP
	ctx := t.Context()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	alice := member(t, ctx, admin, addr, "alice")
	if _, err := alice.Create(ctx, req); err != nil {
		t.Fatal(err)
	}
	r := get(t, client(addr), "http://framed.localhost/")
	wantStatus(t, r, 200, "the page")
	if got := r.header.Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors "+site) || strings.Contains(got, "'none'") {
		t.Errorf("Content-Security-Policy = %q, want frame-ancestors %s", got, site)
	}
	skill, err := alice.Skill(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(skill, "kazari.frame_ancestors") {
		t.Error("the skill of an instance that allows embedding does not name kazari.frame_ancestors")
	}

	off := start(t, testConfig(t))
	addr = off.app.Addrs().HTTP
	admin = apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	if _, err := member(t, ctx, admin, addr, "alice").Create(ctx, req); err == nil || !strings.Contains(err.Error(), "invalid_metadata") {
		t.Errorf("Create with the key on an instance that does not allow embedding: err = %v, want invalid_metadata", err)
	}
}
