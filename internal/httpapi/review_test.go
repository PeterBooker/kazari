package httpapi_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
)

func TestReviewSwitch(t *testing.T) {
	e := newEnv(t, config{})
	if res := e.create(e.alice, "plain"); res.Artifact.Review {
		t.Errorf("POST /v1/artifacts without review: the artifact has review on, want off")
	}
	raw, err := io.ReadAll(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/plain"), token: e.alice}).Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"review":false`) {
		t.Errorf(`GET /v1/artifacts/plain = %s, want "review":false in it`, raw)
	}

	if res := e.create(e.alice, "demo", func(r *api.CreateArtifactRequest) { r.Review = true }); !res.Artifact.Review {
		t.Errorf(`POST /v1/artifacts with "review": true: the artifact has review off, want on`)
	}
	url := e.u("/v1/artifacts/demo")
	stored := func() api.Artifact {
		t.Helper()
		var d api.ArtifactDetail
		e.call(http.MethodGet, url, e.alice, nil, http.StatusOK, &d)
		return d.Artifact
	}
	if !stored().Review {
		t.Errorf("GET /v1/artifacts/demo after the create: review off, want on")
	}

	for _, c := range []struct {
		method string
		review bool
	}{
		{http.MethodPatch, false},
		{http.MethodPatch, true},
		{http.MethodPut, false},
		{http.MethodPut, true},
		{http.MethodPut, true},
	} {
		var res api.PublishResult
		e.call(c.method, url, e.alice, api.UpdateArtifactRequest{Review: &c.review}, http.StatusOK, &res)
		if res.Artifact.Review != c.review || res.Version != 1 || res.Artifact.LatestVersion != 1 {
			t.Errorf(`%s with "review": %t = review %t, version %d, latest %d; want review %t and version 1 still`,
				c.method, c.review, res.Artifact.Review, res.Version, res.Artifact.LatestVersion, c.review)
		}
		if got := stored(); got.Review != c.review || got.LatestVersion != 1 {
			t.Errorf(`after %s with "review": %t, GET has review %t and latest version %d; want %t and 1`,
				c.method, c.review, got.Review, got.LatestVersion, c.review)
		}
	}

	var res api.PublishResult
	e.call(http.MethodPatch, url, e.alice, api.UpdateArtifactRequest{Name: new("Demo")}, http.StatusOK, &res)
	if !res.Artifact.Review {
		t.Errorf("PATCH of the name alone turned review off")
	}
	e.call(http.MethodPut, url, e.alice, api.UpdateArtifactRequest{Review: new(false),
		Files: []api.FileInput{{Path: "index.html", Content: "<h1>second</h1>"}}}, http.StatusOK, &res)
	if res.Artifact.Review || res.Version != 2 {
		t.Errorf(`PUT with files and "review": false = review %t, version %d; want off and version 2`, res.Artifact.Review, res.Version)
	}

	body, ct := multipartBody(t, part{"manifest", []byte(`{"review":true}`)})
	e.expect(e.send(req{method: http.MethodPut, url: url, token: e.alice, body: body, contentType: ct}), http.StatusOK, &res)
	if !res.Artifact.Review || res.Artifact.LatestVersion != 2 {
		t.Errorf(`multipart PUT with a manifest of "review": true = review %t, latest %d; want on and 2`, res.Artifact.Review, res.Artifact.LatestVersion)
	}

	body, ct = multipartBody(t,
		part{"manifest", mustJSON(t, api.CreateManifest{Slug: "bundle", Review: true})},
		part{"bundle", tarGz(t, tarEntry{name: "index.html", body: "<h1>bundle</h1>"})},
	)
	e.expect(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice, body: body, contentType: ct}),
		http.StatusCreated, &res)
	if !res.Artifact.Review {
		t.Errorf(`multipart POST with "review": true in the manifest: the artifact has review off, want on`)
	}

	e.call(http.MethodPut, e.u("/v1/artifacts/absent?create=true"), e.alice, api.UpdateArtifactRequest{Review: new(true),
		Files: []api.FileInput{{Path: "index.html", Content: "<h1>absent</h1>"}}}, http.StatusCreated, &res)
	if !res.Artifact.Review {
		t.Errorf(`PUT ?create=true with "review": true: the artifact has review off, want on`)
	}

	// artifacts:share alone does not flip the switch.
	sharer := e.member("sharer", []string{auth.ScopeRead, auth.ScopeShare})
	e.apiErr(e.jsonReq(http.MethodPatch, e.u("/v1/artifacts/plain"), sharer, api.UpdateArtifactRequest{Review: new(true)}),
		http.StatusForbidden, errcode.Forbidden)
}

// Review cannot be turned on where no comments are kept: the page would wait for a layer that never comes.
func TestReviewSwitchWithReviewOff(t *testing.T) {
	const want = "comments are turned off on this instance, so review cannot be turned on for a page"
	e := newEnv(t, config{noReview: true})
	e.create(e.alice, "demo")
	url := e.u("/v1/artifacts/demo")
	files := []api.FileInput{{Path: "index.html", Content: "<h1>new</h1>"}}
	manifest, ct := multipartBody(t,
		part{"manifest", mustJSON(t, api.CreateManifest{Slug: "bundle", Review: true})},
		part{"bundle", tarGz(t, tarEntry{name: "index.html", body: "<h1>bundle</h1>"})},
	)
	for _, c := range []struct {
		name string
		resp *http.Response
	}{
		{"POST", e.jsonReq(http.MethodPost, e.u("/v1/artifacts"), e.alice, api.CreateArtifactRequest{Slug: "new", Review: true, Files: files})},
		{"multipart POST", e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice, body: manifest, contentType: ct})},
		{"PATCH", e.jsonReq(http.MethodPatch, url, e.alice, api.UpdateArtifactRequest{Review: new(true)})},
		{"PUT", e.jsonReq(http.MethodPut, url, e.alice, api.UpdateArtifactRequest{Review: new(true)})},
		{"PUT with files", e.jsonReq(http.MethodPut, url, e.alice, api.UpdateArtifactRequest{Review: new(true), Files: files})},
		{"PUT ?create=true", e.jsonReq(http.MethodPut, e.u("/v1/artifacts/absent?create=true"), e.alice, api.UpdateArtifactRequest{Review: new(true), Files: files})},
	} {
		if got := e.apiErr(c.resp, http.StatusUnprocessableEntity, errcode.InvalidArgument); got.Message != want {
			t.Errorf(`%s with "review": true: message %q, want %q`, c.name, got.Message, want)
		}
	}
	for _, slug := range []string{"new", "bundle", "absent"} {
		e.apiErr(e.jsonReq(http.MethodGet, e.u("/v1/artifacts/"+slug), e.alice, nil), http.StatusNotFound, errcode.NotFound)
	}
	var res api.PublishResult
	e.call(http.MethodPatch, url, e.alice, api.UpdateArtifactRequest{Review: new(false)}, http.StatusOK, &res)
	if res.Artifact.Review || res.Artifact.LatestVersion != 1 {
		t.Errorf(`PATCH with "review": false = review %t, latest %d; want off and the one version, as the refused PUT with files left it`,
			res.Artifact.Review, res.Artifact.LatestVersion)
	}
}
