package app_test

import (
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
)

// A version's _headers reaches the answers of its own hosts through the
// store, and a later version without the file sends none.
func TestOwnHeadersFromPublishToServe(t *testing.T) {
	in := start(t, testConfig(t))
	addr := in.app.Addrs().HTTP
	ctx := t.Context()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	alice := member(t, ctx, admin, addr, "alice")

	res, err := alice.Create(ctx, api.CreateArtifactRequest{Slug: "fonts", Files: []api.FileInput{
		{Path: "index.html", Content: "page"},
		{Path: "inter.woff2", Content: "wOF2"},
		{Path: "_headers", Content: "/inter.woff2\n  Access-Control-Allow-Origin: *\n  Set-Cookie: a=b\n"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	const warning = "_headers line 3: Set-Cookie cannot be set: a page host sets no cookie for a page, so the header is ignored"
	if len(res.Warnings) != 1 || res.Warnings[0] != warning {
		t.Errorf("Create warnings = %q, want %q", res.Warnings, warning)
	}
	hc := client(addr)
	for _, host := range []string{"fonts.localhost", "fonts--v1.localhost"} {
		r := get(t, hc, "http://"+host+"/inter.woff2")
		wantStatus(t, r, 200, host)
		if got := r.header.Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("%s: Access-Control-Allow-Origin = %q, want *", host, got)
		}
		if got := r.header.Get("Set-Cookie"); got != "" {
			t.Errorf("%s: Set-Cookie = %q, want none", host, got)
		}
	}
	wantStatus(t, get(t, hc, "http://fonts.localhost/_headers"), 404, "the file itself")

	if _, err := alice.Update(ctx, "fonts", api.UpdateArtifactRequest{Files: []api.FileInput{{Path: "_headers", Delete: true}}}); err != nil {
		t.Fatal(err)
	}
	r := get(t, hc, "http://fonts.localhost/inter.woff2")
	wantStatus(t, r, 200, "version 2")
	if got := r.header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("version 2 without the file: Access-Control-Allow-Origin = %q, want none", got)
	}
	if got := get(t, hc, "http://fonts--v1.localhost/inter.woff2").header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("version 1 after version 2: Access-Control-Allow-Origin = %q, want *", got)
	}
}
