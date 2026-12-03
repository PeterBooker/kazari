package app_test

import (
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
)

// The canonical link of a version host is built from the instance's
// external address, port and scheme included.
func TestVersionHostNamesThePublishedAddress(t *testing.T) {
	cfg := testConfig(t)
	in := start(t, cfg)
	addr := in.app.Addrs().HTTP
	ctx := t.Context()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	alice := member(t, ctx, admin, addr, "alice")
	_, err := alice.Create(ctx, api.CreateArtifactRequest{Slug: "notes", Files: []api.FileInput{{Path: "docs/index.html", Content: "page"}}})
	if err != nil {
		t.Fatal(err)
	}
	hc := client(addr)
	r := get(t, hc, "http://notes--v1.localhost/docs/")
	wantStatus(t, r, 200, "version host")
	if got, want := r.header.Get("Link"), "<"+cfg.ExternalURL("notes")+`docs/>; rel="canonical"`; got != want {
		t.Errorf("version host: Link = %q, want %q", got, want)
	}
	r = get(t, hc, "http://notes.localhost/docs/")
	wantStatus(t, r, 200, "published host")
	if got := r.header.Get("Link"); got != "" {
		t.Errorf("published host: Link = %q, want none", got)
	}
}
