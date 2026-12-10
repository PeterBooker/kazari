package httpapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/httpapi"
	"github.com/PeterBooker/kazari/internal/textedit"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
)

func TestCreateJSON(t *testing.T) {
	e := newEnv(t, config{})
	png := []byte{0x89, 'P', 'N', 'G', 0, 1, 2, 3}
	var res artifact.PublishResult
	e.call(http.MethodPost, e.u("/v1/artifacts"), e.alice, artifact.CreateBody{
		Slug:     "demo",
		Name:     "Demo",
		Metadata: map[string]string{"team": "web"},
		Files: []artifact.FileBody{
			{Path: "index.html", Content: "<h1>hi</h1>"},
			{Path: "img/logo.png", Content: base64.StdEncoding.EncodeToString(png), Encoding: "base64"},
			{Path: "notes.txt", Content: "plain", Encoding: "utf8"},
		},
	}, http.StatusCreated, &res)

	if res.URL != "https://demo.art.test/" || res.Version != 1 {
		t.Errorf("result url %q version %d", res.URL, res.Version)
	}
	if a := res.Artifact; a.Owner != "alice" || a.Name != "Demo" || a.Metadata["team"] != "web" || a.PublishedVersion != 1 {
		t.Errorf("artifact = %+v", a)
	}
	if got := e.read(e.alice, "demo", "img/logo.png", 0); got != string(png) {
		t.Errorf("logo.png = %q, want %q", got, png)
	}
	if got := e.read(e.alice, "demo", "notes.txt", 1); got != "plain" {
		t.Errorf("notes.txt = %q", got)
	}
}

// Inline base64 is read as over MCP.
func TestCreateJSONLenientBase64(t *testing.T) {
	e := newEnv(t, config{})
	png := []byte{0x89, 'P', 'N', 'G', 0, 1, 2, 3}
	padded := base64.StdEncoding.EncodeToString(png)
	sent := map[string]artifact.FileBody{
		"unpadded.png": {Content: base64.RawStdEncoding.EncodeToString(png), Encoding: "base64"},
		"spaced.png":   {Content: padded[:4] + " \t" + padded[4:], Encoding: "base64"},
		"data.png":     {Content: "data:image/png;base64," + padded, Encoding: "Base64"},
		"notes.txt":    {Content: "plain", Encoding: "UTF-8"},
	}
	var files []artifact.FileBody
	for path, f := range sent {
		f.Path = path
		files = append(files, f)
	}
	e.call(http.MethodPost, e.u("/v1/artifacts"), e.alice, artifact.CreateBody{Slug: "demo", Files: files},
		http.StatusCreated, nil)
	for path := range sent {
		want := string(png)
		if path == "notes.txt" {
			want = "plain"
		}
		if got := e.read(e.alice, "demo", path, 0); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestCreateMultipart(t *testing.T) {
	e := newEnv(t, config{})
	html := "<!doctype html><h1>bundle</h1>"
	bundle := tarGz(t,
		tarEntry{name: "./", typ: '5'},
		tarEntry{name: "./index.html", body: html},
		tarEntry{name: "css/", typ: '5'},
		tarEntry{name: "css/site.css", body: "h1{}"},
		tarEntry{name: "link.html", typ: '2', linkTo: "index.html"},
	)
	body, ct := multipartBody(t,
		part{"manifest", mustJSON(t, artifact.CreateManifest{Slug: "bundle", Name: "Bundle", Label: "first"})},
		part{"bundle", bundle},
	)
	var res artifact.PublishResult
	e.expect(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice, body: body, contentType: ct}),
		http.StatusCreated, &res)
	if res.URL != "https://bundle.art.test/" || res.Version != 1 || res.Artifact.Name != "Bundle" {
		t.Errorf("result = %+v", res)
	}

	resp := e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/bundle/files/index.html"), token: e.alice})
	var got bytes.Buffer
	got.ReadFrom(resp.Body)
	if resp.StatusCode != http.StatusOK || got.String() != html {
		t.Fatalf("index.html: %d %q", resp.StatusCode, got.String())
	}
	wantHeaders := map[string]string{
		"Content-Type":           "text/html; charset=utf-8",
		"ETag":                   `"` + sha(html) + `"`,
		"X-Content-Type-Options": "nosniff",
		"Cache-Control":          "private, no-cache",
		"Content-Disposition":    "inline; filename=index.html",
		// Artifact HTML must not run on the api origin.
		"Content-Security-Policy": "default-src 'none'; sandbox",
	}
	for k, v := range wantHeaders {
		if g := resp.Header.Get(k); g != v {
			t.Errorf("%s = %q, want %q", k, g, v)
		}
	}

	resp = e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/bundle/files/index.html"), token: e.alice,
		header: map[string]string{"If-None-Match": `"` + sha(html) + `"`}})
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("conditional GET: status %d, want 304", resp.StatusCode)
	}

	var d artifact.Detail
	e.call(http.MethodGet, e.u("/v1/artifacts/bundle?files=true"), e.alice, nil, http.StatusOK, &d)
	if len(d.Versions) != 1 {
		t.Fatalf("versions = %+v", d.Versions)
	}
	var paths []string
	for _, f := range d.Versions[0].Files {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"css/site.css", "index.html"}) {
		t.Errorf("files = %v", paths)
	}
	if d.Versions[0].Label != "first" || d.Versions[0].URL != "https://bundle--v1.art.test/" {
		t.Errorf("version = %+v", d.Versions[0])
	}

	e.call(http.MethodGet, e.u("/v1/artifacts/bundle"), e.alice, nil, http.StatusOK, &d)
	if len(d.Versions[0].Files) != 0 {
		t.Errorf("files listed without files=true: %+v", d.Versions[0].Files)
	}
}

// One read may not assemble versions times files.
func TestGetArtifactPagesFileLists(t *testing.T) {
	const maxListed = 5000
	e := newEnv(t, config{})
	reader := e.member("reader", []string{"artifacts:read"})
	alice := artifact.Actor{Handle: "alice"}
	var rows []artifact.FileInput
	for i := range 2000 {
		rows = append(rows, artifact.FileInput{Path: fmt.Sprintf("f%d", i), Content: strings.NewReader("")})
	}
	if _, _, err := e.art.Create(e.ctx, alice, artifact.CreateRequest{Slug: "wide", Files: rows}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, _, err := e.art.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "wide",
			Files: []artifact.FileInput{{Path: "f0", Content: strings.NewReader(fmt.Sprint(i))}}}); err != nil {
			t.Fatal(err)
		}
	}

	listed := map[int]int{}
	url := e.u("/v1/artifacts/wide?files=true")
	for pages := 0; ; pages++ {
		if pages == 3 {
			t.Fatal("no end after 3 pages")
		}
		var page struct {
			Versions []struct {
				Number int                 `json:"number"`
				Files  []artifact.FileView `json:"files"`
			} `json:"versions"`
			Next int `json:"next_files_before"`
		}
		e.call(http.MethodGet, url, reader, nil, http.StatusOK, &page)
		if len(page.Versions) != 3 {
			t.Fatalf("versions = %d, want the 3 records on every page", len(page.Versions))
		}
		if pages == 0 && len(page.Versions[0].Files) == 0 {
			t.Error("first page has no files for the latest version")
		}
		total := 0
		for _, v := range page.Versions {
			if len(v.Files) > 0 {
				listed[v.Number]++
			}
			total += len(v.Files)
		}
		if total > maxListed {
			t.Fatalf("one response listed %d files, want at most %d", total, maxListed)
		}
		if page.Next == 0 {
			break
		}
		url = e.u("/v1/artifacts/wide?files=true&files_before=" + strconv.Itoa(page.Next))
	}
	if diff := cmp.Diff(map[int]int{1: 1, 2: 1, 3: 1}, listed); diff != "" {
		t.Errorf("times each version was listed (-want +got):\n%s", diff)
	}

	resp := e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/wide?files=true&files_before=-1"), token: reader})
	e.apiErr(resp, http.StatusUnprocessableEntity, errcode.InvalidArgument)
}

func TestCreateErrors(t *testing.T) {
	e := newEnv(t, config{artifact: artifact.Options{MaxFileBytes: 64}})
	e.create(e.alice, "taken")

	file := []artifact.FileBody{{Path: "index.html", Content: "x"}}
	tests := []struct {
		name   string
		body   string
		ct     string
		status int
		code   string
	}{
		{"duplicate slug", string(mustJSON(t, artifact.CreateBody{Slug: "taken", Files: file})), "application/json", 409, errcode.SlugTaken},
		{"invalid slug", string(mustJSON(t, artifact.CreateBody{Slug: "Bad_Slug!", Files: file})), "application/json", 422, errcode.InvalidSlug},
		{"oversize file", string(mustJSON(t, artifact.CreateBody{Slug: "big", Files: []artifact.FileBody{{Path: "a.txt", Content: strings.Repeat("x", 65)}}})), "application/json", 413, errcode.TooLarge},
		{"delete on create", string(mustJSON(t, artifact.CreateBody{Slug: "del", Files: []artifact.FileBody{{Path: "a.txt", Delete: true}}})), "application/json", 422, errcode.InvalidArgument},
		{"bad encoding", string(mustJSON(t, artifact.CreateBody{Slug: "enc", Files: []artifact.FileBody{{Path: "a.txt", Content: "x", Encoding: "hex"}}})), "application/json", 422, errcode.InvalidArgument},
		{"bad base64", string(mustJSON(t, artifact.CreateBody{Slug: "b64", Files: []artifact.FileBody{{Path: "a.txt", Content: "!!", Encoding: "base64"}}})), "application/json", 422, errcode.InvalidArgument},
		{"invalid path", string(mustJSON(t, artifact.CreateBody{Slug: "path", Files: []artifact.FileBody{{Path: "../x", Content: "x"}}})), "application/json", 422, errcode.InvalidPath},
		{"no files", `{"slug":"empty"}`, "application/json", 422, errcode.InvalidArgument},
		{"unknown field", `{"slug":"x","bogus":1}`, "application/json", 422, errcode.InvalidArgument},
		{"trailing data", `{"slug":"x"} {}`, "application/json", 422, errcode.InvalidArgument},
		{"empty body", ``, "application/json", 422, errcode.InvalidArgument},
		{"malformed", `{"slug":`, "application/json", 422, errcode.InvalidArgument},
		{"unknown upload", `{"slug":"up","upload_id":"AAAAAAAAAAAAAAAAAAAAAA"}`, "application/json", 404, errcode.UploadNotFound},
		{"unsupported type", `slug=x`, "application/x-www-form-urlencoded", 415, errcode.InvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := e.with(t)
			resp := e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice,
				body: strings.NewReader(tt.body), contentType: tt.ct})
			e.apiErr(resp, tt.status, tt.code)
		})
	}

	multipartTests := []struct {
		name   string
		parts  []part
		status int
		code   string
	}{
		{"bundle first", []part{{"bundle", tarGz(t, tarEntry{name: "a", body: "a"})}, {"manifest", []byte(`{"slug":"mp-one"}`)}}, 422, errcode.InvalidArgument},
		{"no bundle", []part{{"manifest", []byte(`{"slug":"mp-two"}`)}}, 422, errcode.InvalidArgument},
		{"not gzip", []part{{"manifest", []byte(`{"slug":"mp-three"}`)}, {"bundle", []byte("plain")}}, 422, errcode.InvalidArgument},
		{"bad manifest", []part{{"manifest", []byte(`{"slug":"mp-four","x":1}`)}, {"bundle", tarGz(t)}}, 422, errcode.InvalidArgument},
		{"oversize file in bundle", []part{{"manifest", []byte(`{"slug":"mp-five"}`)}, {"bundle", tarGz(t, tarEntry{name: "a", body: strings.Repeat("x", 65)})}}, 413, errcode.TooLarge},
		{"traversal in bundle", []part{{"manifest", []byte(`{"slug":"mp-six"}`)}, {"bundle", tarGz(t, tarEntry{name: "../a", body: "a"})}}, 422, errcode.InvalidPath},
	}
	for _, tt := range multipartTests {
		t.Run(tt.name, func(t *testing.T) {
			e := e.with(t)
			body, ct := multipartBody(t, tt.parts...)
			resp := e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice, body: body, contentType: ct})
			e.apiErr(resp, tt.status, tt.code)
		})
	}
}

func TestBodyCaps(t *testing.T) {
	e := newEnv(t, config{user: httpapi.UserOptions{MaxBodyBytes: 1024}})
	body := mustJSON(t, artifact.CreateBody{Slug: "big", Files: []artifact.FileBody{{Path: "a.txt", Content: strings.Repeat("x", 1400)}}})
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice,
		body: bytes.NewReader(body), contentType: "application/json"}), 413, errcode.TooLarge)

	// The cap is the body limit in base64, so base64 can carry nearly as many bytes as a bundle.
	e.call(http.MethodPost, e.u("/v1/artifacts"), e.alice, artifact.CreateBody{Slug: "fits", Files: []artifact.FileBody{
		{Path: "a.bin", Content: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xff}, 900)), Encoding: "base64"}}},
		http.StatusCreated, nil)

	mp, ct := multipartBody(t, part{"manifest", []byte(`{"slug":"bomb"}`)},
		part{"bundle", tarGz(t, tarEntry{name: "a.txt", body: strings.Repeat("0", 4096)})})
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice, body: mp, contentType: ct}),
		413, errcode.TooLarge)
}

func TestList(t *testing.T) {
	e := newEnv(t, config{})
	bob := e.member("bob", nil)
	e.create(e.alice, "alpha", func(r *artifact.CreateBody) { r.Metadata = map[string]string{"k": "v"} })
	e.create(e.alice, "beta", func(r *artifact.CreateBody) { r.Metadata = map[string]string{"k": "w"} })
	e.create(bob, "gamma", func(r *artifact.CreateBody) { r.Metadata = map[string]string{"k": "v"} })

	slugs := func(query string) []string {
		t.Helper()
		var l artifact.List
		e.call(http.MethodGet, e.u("/v1/artifacts"+query), e.alice, nil, http.StatusOK, &l)
		var out []string
		for _, a := range l.Items {
			out = append(out, a.Slug)
		}
		slices.Sort(out)
		return out
	}
	tests := []struct {
		query string
		want  []string
	}{
		{"", []string{"alpha", "beta", "gamma"}},
		{"?mine=created", []string{"alpha", "beta"}},
		{"?metadata.k=v", []string{"alpha", "gamma"}},
		{"?mine=created&metadata.k=v", []string{"alpha"}},
		{"?stale=only", nil},
		{"?q=A", []string{"alpha", "beta", "gamma"}},
		{"?q=ALP", []string{"alpha"}},
		{"?q=et&mine=created", []string{"beta"}},
		{"?visibility=public", []string{"alpha", "beta", "gamma"}},
		{"?visibility=unlisted", nil},
	}
	for _, tt := range tests {
		if got := slugs(tt.query); !slices.Equal(got, tt.want) {
			t.Errorf("list %q = %v, want %v", tt.query, got, tt.want)
		}
	}

	var page artifact.List
	e.call(http.MethodGet, e.u("/v1/artifacts?limit=2"), e.alice, nil, http.StatusOK, &page)
	if len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("first page = %+v", page)
	}
	var next artifact.List
	e.call(http.MethodGet, e.u("/v1/artifacts?limit=2&cursor="+page.NextCursor), e.alice, nil, http.StatusOK, &next)
	if len(next.Items) != 1 || next.NextCursor != "" {
		t.Errorf("second page = %+v", next)
	}

	for _, q := range []string{"?limit=x", "?mine=nobody", "?stale=maybe", "?visibility=secret"} {
		e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts" + q), token: e.alice}), 422, errcode.InvalidArgument)
	}
}

func TestUpdate(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo", func(r *artifact.CreateBody) {
		r.Files = append(r.Files, artifact.FileBody{Path: "old.txt", Content: "old"})
	})
	url := e.u("/v1/artifacts/demo")
	change := artifact.UpdateBody{
		Label: "second",
		Files: []artifact.FileBody{{Path: "new.txt", Content: "new"}, {Path: "old.txt", Delete: true}},
	}

	e.apiErr(e.send(req{method: http.MethodPut, url: url, token: e.alice, body: bytes.NewReader(mustJSON(t, change)),
		contentType: "application/json", header: map[string]string{"If-Match": `"5"`}}), 412, errcode.VersionConflict)
	e.apiErr(e.send(req{method: http.MethodPut, url: url, token: e.alice, body: bytes.NewReader(mustJSON(t, change)),
		contentType: "application/json", header: map[string]string{"If-Match": `"abc"`}}), 422, errcode.InvalidArgument)

	var res artifact.PublishResult
	e.call(http.MethodPut, url, e.alice, change, http.StatusOK, &res, "If-Match", `"1"`)
	if res.Version != 2 || res.Artifact.LatestVersion != 2 || res.Artifact.PublishedVersion != 2 {
		t.Fatalf("update result = %+v", res)
	}
	var d artifact.Detail
	e.call(http.MethodGet, url+"?files=true", e.alice, nil, http.StatusOK, &d)
	var paths []string
	for _, f := range d.Versions[0].Files { // newest first
		paths = append(paths, f.Path)
	}
	if d.Versions[0].Number != 2 || !slices.Equal(paths, []string{"index.html", "new.txt"}) {
		t.Errorf("version 2 = %d %v", d.Versions[0].Number, paths)
	}

	stale := artifact.UpdateBody{ExpectedVersion: 1, Files: []artifact.FileBody{{Path: "x.txt", Content: "x"}}}
	e.apiErr(e.send(req{method: http.MethodPut, url: url, token: e.alice, body: bytes.NewReader(mustJSON(t, stale)),
		contentType: "application/json"}), 412, errcode.VersionConflict)

	manifest := artifact.UpdateBody{Name: new("Renamed"), Files: []artifact.FileBody{{Path: "new.txt", Delete: true}}}
	body, ct := multipartBody(t, part{"manifest", mustJSON(t, manifest)},
		part{"bundle", tarGz(t, tarEntry{name: "./about.html", body: "about"})})
	e.expect(e.send(req{method: http.MethodPut, url: url, token: e.alice, body: body, contentType: ct,
		header: map[string]string{"If-Match": "2"}}), http.StatusOK, &res)
	if res.Version != 3 || res.Artifact.Name != "Renamed" {
		t.Errorf("multipart update = %+v", res)
	}
	if got := e.read(e.alice, "demo", "about.html", 3); got != "about" {
		t.Errorf("about.html = %q", got)
	}
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/demo/files/new.txt"), token: e.alice}), 404, errcode.FileNotFound)

	body, ct = multipartBody(t, part{"manifest", []byte(`{"description":"d"}`)})
	e.expect(e.send(req{method: http.MethodPut, url: url, token: e.alice, body: body, contentType: ct}), http.StatusOK, &res)
	if res.Artifact.Description != "d" || res.Artifact.LatestVersion != 3 {
		t.Errorf("fields-only multipart update = %+v", res.Artifact)
	}

	e.apiErr(e.send(req{method: http.MethodPut, url: e.u("/v1/artifacts/missing"), token: e.alice,
		body: strings.NewReader(`{"name":"x"}`), contentType: "application/json"}), 404, errcode.NotFound)
}

func TestPatch(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo", func(r *artifact.CreateBody) { r.Metadata = map[string]string{"a": "1", "b": "2"} })
	url := e.u("/v1/artifacts/demo")

	var res artifact.PublishResult
	e.call(http.MethodPatch, url, e.alice, artifact.UpdateBody{
		Name:     new("New name"),
		Metadata: map[string]*string{"a": nil, "c": new("3")},
	}, http.StatusOK, &res)
	if res.Artifact.Name != "New name" || res.Version != 1 || res.Artifact.LatestVersion != 1 {
		t.Errorf("patch = %+v", res)
	}
	if md := res.Artifact.Metadata; md["a"] != "" || md["b"] != "2" || md["c"] != "3" {
		t.Errorf("metadata = %v", md)
	}

	e.apiErr(e.send(req{method: http.MethodPatch, url: url, token: e.alice,
		body: strings.NewReader(`{"files":[{"path":"x","content":"x"}]}`), contentType: "application/json"}), 422, errcode.InvalidArgument)
	e.apiErr(e.send(req{method: http.MethodPatch, url: url, token: e.alice,
		body: strings.NewReader(`{"upload_id":"x"}`), contentType: "application/json"}), 422, errcode.InvalidArgument)
	e.apiErr(e.send(req{method: http.MethodPatch, url: url, token: e.alice,
		body: strings.NewReader(`{"visibility":"secret"}`), contentType: "application/json"}), 422, errcode.InvalidArgument)

	e.call(http.MethodPatch, url, e.alice, artifact.UpdateBody{Visibility: new("unpublished")}, http.StatusOK, &res)
	if res.Artifact.UnpublishedAt == nil || !res.Artifact.UnpublishedAt.Equal(t0) {
		t.Errorf("unpublished_at = %v", res.Artifact.UnpublishedAt)
	}
	e.call(http.MethodPatch, url, e.alice, artifact.UpdateBody{Visibility: new("unlisted")}, http.StatusOK, &res)
	if res.Artifact.UnpublishedAt != nil || res.Artifact.Visibility != "unlisted" {
		t.Errorf("after unlisted: %+v", res.Artifact)
	}

	e.call(http.MethodDelete, url, e.alice, nil, http.StatusNoContent, nil)
	e.apiErr(e.send(req{method: http.MethodPatch, url: url, token: e.alice,
		body: strings.NewReader(`{"name":"x"}`), contentType: "application/json"}), 404, errcode.NotFound)
	e.call(http.MethodPatch, url, e.alice, artifact.UpdateBody{Restore: true}, http.StatusOK, &res)
	if res.Artifact.DeletedAt != nil {
		t.Errorf("restored artifact still deleted: %+v", res.Artifact)
	}
}

func TestPublishAndStale(t *testing.T) {
	e := newEnv(t, config{artifact: artifact.Options{Lifecycle: artifact.Lifecycle{DefaultGrace: units.Duration(24 * time.Hour)}}})
	e.create(e.alice, "demo")
	e.call(http.MethodPut, e.u("/v1/artifacts/demo"), e.alice,
		artifact.UpdateBody{Files: []artifact.FileBody{{Path: "index.html", Content: "v2"}}}, http.StatusOK, nil)

	var res artifact.PublishResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/publish"), e.alice, artifact.PublishBody{Version: 1}, http.StatusOK, &res)
	if res.Version != 1 || res.Artifact.PublishedVersion != 1 || res.Artifact.LatestVersion != 2 {
		t.Errorf("rollback = %+v", res)
	}
	if got := e.read(e.alice, "demo", "index.html", 0); got != "<h1>demo</h1>" {
		t.Errorf("published index.html = %q", got)
	}
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts/demo/publish"), token: e.alice,
		body: strings.NewReader(`{"version":9}`), contentType: "application/json"}), 404, errcode.VersionNotFound)
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts/demo/publish"), token: e.alice,
		body: strings.NewReader(`{}`), contentType: "application/json"}), 422, errcode.InvalidArgument)

	var st artifact.StaleResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/stale"), e.alice, artifact.StaleBody{Grace: "48h"}, http.StatusOK, &st)
	if !st.StaleAt.Equal(t0) || !st.ExpiresAt.Equal(t0.Add(48*time.Hour)) {
		t.Errorf("stale = %+v", st)
	}
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/stale"), e.alice, nil, http.StatusOK, &st)
	if !st.ExpiresAt.Equal(t0.Add(24 * time.Hour)) {
		t.Errorf("default grace expires_at = %v", st.ExpiresAt)
	}
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts/demo/stale"), token: e.alice,
		body: strings.NewReader(`{"grace":"soon"}`), contentType: "application/json"}), 422, errcode.InvalidArgument)

	e.call(http.MethodDelete, e.u("/v1/artifacts/demo/stale"), e.alice, nil, http.StatusOK, &res)
	if res.Artifact.StaleAt != nil || res.Artifact.ExpiresAt != nil || res.Version != 1 {
		t.Errorf("unstale = %+v", res)
	}
}

func TestChunkedUpload(t *testing.T) {
	e := newEnv(t, config{upload: upload.Options{MaxChunkBytes: 16}})
	var up upload.View
	e.call(http.MethodPost, e.u("/v1/uploads"), e.alice, nil, http.StatusCreated, &up)
	if up.UploadID == "" || up.MaxChunkBytes != 16 || up.MaxTotalBytes != artifact.DefaultMaxVersionBytes || !up.ExpiresAt.After(t0) {
		t.Fatalf("upload = %+v", up)
	}
	chunk := func(path, offset, body, ct string) *http.Response {
		t.Helper()
		url := e.u("/v1/uploads/" + up.UploadID + "/files/" + path)
		if offset != "" {
			url += "?offset=" + offset
		}
		return e.send(req{method: http.MethodPatch, url: url, token: e.alice, body: strings.NewReader(body), contentType: ct})
	}

	var cr upload.ChunkResult
	e.expect(chunk("big/data.txt", "0", "hello ", "application/octet-stream"), http.StatusOK, &cr)
	if cr.Path != "big/data.txt" || cr.BytesReceived != 6 {
		t.Errorf("chunk 1 = %+v", cr)
	}
	e.expect(chunk("big/data.txt", "6", "world", ""), http.StatusOK, &cr)
	if cr.BytesReceived != 11 {
		t.Errorf("chunk 2 = %+v", cr)
	}
	e.expect(chunk("big/data.txt", "6", "world", ""), http.StatusOK, &cr)
	if cr.BytesReceived != 11 {
		t.Errorf("retried chunk = %+v", cr)
	}
	ae := e.apiErr(chunk("big/data.txt", "3", "xx", ""), http.StatusConflict, errcode.OffsetMismatch)
	if ae.Current == nil || *ae.Current != 11 {
		t.Errorf("mismatch current = %v", ae.Current)
	}
	e.apiErr(chunk("big/data.txt", "", "x", ""), 422, errcode.InvalidArgument)
	e.apiErr(chunk("big/data.txt", "-1", "x", ""), 422, errcode.InvalidArgument)
	e.apiErr(chunk("big/other.txt", "0", strings.Repeat("x", 17), ""), 413, errcode.TooLarge)
	e.expect(chunk("page.html", "0", "<p>staged</p>", "text/html"), http.StatusOK, &cr)

	bob := e.member("bob", nil)
	e.apiErr(e.send(req{method: http.MethodPatch, url: e.u("/v1/uploads/" + up.UploadID + "/files/x?offset=0"), token: bob,
		body: strings.NewReader("x")}), 404, errcode.UploadNotFound)

	var res artifact.PublishResult
	e.call(http.MethodPost, e.u("/v1/artifacts"), e.alice, artifact.CreateBody{
		Slug:     "chunked",
		UploadID: up.UploadID,
		Files:    []artifact.FileBody{{Path: "index.html", Content: "inline"}, {Path: "page.html", Content: "inline wins"}},
	}, http.StatusCreated, &res)
	if got := e.read(e.alice, "chunked", "big/data.txt", 0); got != "hello world" {
		t.Errorf("staged file = %q", got)
	}
	if got := e.read(e.alice, "chunked", "page.html", 0); got != "inline wins" {
		t.Errorf("page.html = %q", got)
	}

	e.apiErr(chunk("late.txt", "0", "x", ""), 404, errcode.UploadNotFound)

	var up2 upload.View
	e.call(http.MethodPost, e.u("/v1/uploads"), e.alice, nil, http.StatusCreated, &up2)
	e.call(http.MethodPatch, e.u("/v1/uploads/"+up2.UploadID+"/files/a.txt?offset=0"), e.alice, nil, http.StatusOK, nil)
	e.expect(e.send(req{method: http.MethodPatch, url: e.u("/v1/uploads/" + up2.UploadID + "/files/b.txt?offset=0"),
		token: e.alice, body: strings.NewReader("b")}), http.StatusOK, nil)
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice, contentType: "application/json",
		body: bytes.NewReader(mustJSON(t, artifact.CreateBody{Slug: "chunked", UploadID: up2.UploadID}))}),
		409, errcode.SlugTaken)
	e.apiErr(e.send(req{method: http.MethodPut, url: e.u("/v1/artifacts/chunked"), token: e.alice, contentType: "application/json",
		body: bytes.NewReader(mustJSON(t, artifact.UpdateBody{UploadID: up2.UploadID, ExpectedVersion: 9}))}),
		412, errcode.VersionConflict)
	if _, err := e.uploads.Get(e.ctx, "alice", up2.UploadID); err != nil {
		t.Errorf("upload after refused publishes: %v", err)
	}
	e.call(http.MethodPost, e.u("/v1/artifacts"), e.alice, artifact.CreateBody{Slug: "chunked-2", UploadID: up2.UploadID},
		http.StatusCreated, nil)
	if _, err := e.uploads.Get(e.ctx, "alice", up2.UploadID); !errors.Is(err, artifact.ErrUploadNotFound) {
		t.Errorf("upload after a publish: err = %v, want ErrUploadNotFound", err)
	}

	var up3 upload.View
	e.call(http.MethodPost, e.u("/v1/uploads"), e.alice, nil, http.StatusCreated, &up3)
	e.call(http.MethodDelete, e.u("/v1/uploads/"+up3.UploadID), e.alice, nil, http.StatusNoContent, nil)
	e.apiErr(e.send(req{method: http.MethodDelete, url: e.u("/v1/uploads/" + up3.UploadID), token: e.alice}), 404, errcode.UploadNotFound)
}

func TestUpdateWithUpload(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo", func(r *artifact.CreateBody) {
		r.Files = append(r.Files, artifact.FileBody{Path: "gone.txt", Content: "x"})
	})
	var up upload.View
	e.call(http.MethodPost, e.u("/v1/uploads"), e.alice, nil, http.StatusCreated, &up)
	e.expect(e.send(req{method: http.MethodPatch, url: e.u("/v1/uploads/" + up.UploadID + "/files/data.bin?offset=0"),
		token: e.alice, body: strings.NewReader("data")}), http.StatusOK, nil)
	var res artifact.PublishResult
	e.call(http.MethodPut, e.u("/v1/artifacts/demo"), e.alice, artifact.UpdateBody{
		UploadID: up.UploadID,
		Files:    []artifact.FileBody{{Path: "gone.txt", Delete: true}},
	}, http.StatusOK, &res)
	if res.Version != 2 {
		t.Fatalf("update = %+v", res)
	}
	if got := e.read(e.alice, "demo", "data.bin", 2); got != "data" {
		t.Errorf("data.bin = %q", got)
	}
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/demo/files/gone.txt"), token: e.alice}), 404, errcode.FileNotFound)
}

// As the CI preview workflow does.
func TestStaleWithoutDeleteScope(t *testing.T) {
	e := newEnv(t, config{})
	rw := []string{auth.ScopeRead, auth.ScopeWrite}
	carol := e.member("carol", rw)
	aliceCI := e.member("alice", rw)
	e.create(e.alice, "demo")
	e.create(carol, "preview")
	stale := func(token, slug string) *http.Response {
		return e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts/" + slug + "/stale"), token: token,
			body: bytes.NewReader(mustJSON(e.t, artifact.StaleBody{Grace: "72h"})), contentType: "application/json"})
	}

	e.apiErr(stale(carol, "demo"), http.StatusForbidden, errcode.Forbidden)
	name := "carol was here"
	e.call(http.MethodPatch, e.u("/v1/artifacts/demo"), carol, artifact.UpdateBody{Name: &name}, http.StatusOK, nil)
	e.apiErr(stale(carol, "demo"), http.StatusForbidden, errcode.Forbidden)
	var d artifact.Detail
	e.call(http.MethodGet, e.u("/v1/artifacts/demo"), e.alice, nil, http.StatusOK, &d)
	if d.Artifact.StaleAt != nil || d.Artifact.ExpiresAt != nil {
		t.Errorf("refused call left a mark: %+v", d.Artifact)
	}

	e.expect(stale(carol, "preview"), http.StatusOK, nil)
	e.expect(stale(aliceCI, "demo"), http.StatusOK, nil)
	e.call(http.MethodDelete, e.u("/v1/artifacts/demo/stale"), aliceCI, nil, http.StatusOK, nil)
	e.expect(stale(e.member("dave", nil), "demo"), http.StatusOK, nil)
	if _, err := e.users.CreateUser(e.ctx, user.CreateUserRequest{Handle: "root", Role: user.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	_, admin, err := e.users.IssueKey(e.ctx, user.IssueKeyRequest{Handle: "root", Label: "test", Scopes: auth.AllScopes})
	if err != nil {
		t.Fatal(err)
	}
	e.expect(stale(admin, "demo"), http.StatusOK, nil)
}

func TestDelete(t *testing.T) {
	e := newEnv(t, config{})
	noDelete := e.member("alice", []string{auth.ScopeRead, auth.ScopeWrite})
	e.create(e.alice, "demo")
	e.create(e.alice, "other")

	e.apiErr(e.send(req{method: http.MethodDelete, url: e.u("/v1/artifacts/demo"), token: noDelete}), 403, errcode.Forbidden)
	e.apiErr(e.send(req{method: http.MethodDelete, url: e.u("/v1/artifacts/demo?hard=true"), token: noDelete}), 403, errcode.Forbidden)
	e.apiErr(e.send(req{method: http.MethodDelete, url: e.u("/v1/artifacts/demo?hard=maybe"), token: e.alice}), 422, errcode.InvalidArgument)

	e.call(http.MethodDelete, e.u("/v1/artifacts/demo"), e.alice, nil, http.StatusNoContent, nil)
	var d artifact.Detail
	e.call(http.MethodGet, e.u("/v1/artifacts/demo"), e.alice, nil, http.StatusOK, &d)
	if d.Artifact.DeletedAt == nil {
		t.Errorf("soft-deleted artifact has no deleted_at: %+v", d.Artifact)
	}
	if got := e.read(e.alice, "demo", "index.html", 0); got != "<h1>demo</h1>" {
		t.Errorf("soft-deleted content = %q", got)
	}

	e.call(http.MethodDelete, e.u("/v1/artifacts/other?hard=true"), e.alice, nil, http.StatusNoContent, nil)
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/other"), token: e.alice}), 410, errcode.Gone)
	e.apiErr(e.send(req{method: http.MethodDelete, url: e.u("/v1/artifacts/missing"), token: e.alice}), 404, errcode.NotFound)
}

func TestReadFileErrors(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo")
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/demo/files/nope.html"), token: e.alice}), 404, errcode.FileNotFound)
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/demo/files/index.html?version=7"), token: e.alice}), 404, errcode.VersionNotFound)
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/demo/files/index.html?version=x"), token: e.alice}), 422, errcode.InvalidArgument)
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/missing/files/index.html"), token: e.alice}), 404, errcode.NotFound)
}

func TestAuthAndRouting(t *testing.T) {
	e := newEnv(t, config{})
	ro := e.member("alice", readOnly)
	e.create(e.alice, "demo")

	for _, token := range []string{"", "kzk_bogus"} {
		resp := e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts"), token: token})
		e.apiErr(resp, http.StatusUnauthorized, errcode.Unauthorized)
		if !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Errorf("token %q: WWW-Authenticate = %q", token, resp.Header.Get("WWW-Authenticate"))
		}
	}

	e.call(http.MethodGet, e.u("/v1/artifacts/demo"), ro, nil, http.StatusOK, nil)
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: ro, contentType: "application/json",
		body: bytes.NewReader(mustJSON(t, artifact.CreateBody{Slug: "x"}))}), 403, errcode.Forbidden)
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/uploads"), token: ro}), 403, errcode.Forbidden)

	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/nothing"), token: e.alice}), 404, errcode.NotFound)
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/elsewhere"), token: e.alice}), 404, errcode.NotFound)
	resp := e.send(req{method: http.MethodPost, url: e.u("/v1/me"), token: e.alice})
	e.apiErr(resp, http.StatusMethodNotAllowed, errcode.MethodNotAllowed)
	if allow := resp.Header.Get("Allow"); !strings.Contains(allow, "GET") {
		t.Errorf("Allow = %q", allow)
	}
	resp = e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts/demo/files/index.html"), token: e.alice})
	e.apiErr(resp, http.StatusMethodNotAllowed, errcode.MethodNotAllowed)
}

func TestRateLimits(t *testing.T) {
	t.Run("per key writes", func(t *testing.T) {
		e := newEnv(t, config{writeRate: 1})
		e.call(http.MethodPost, e.u("/v1/uploads"), e.alice, nil, http.StatusCreated, nil)
		resp := e.send(req{method: http.MethodPost, url: e.u("/v1/uploads"), token: e.alice})
		e.apiErr(resp, http.StatusTooManyRequests, errcode.RateLimited)
		if ra := resp.Header.Get("Retry-After"); ra != "60" {
			t.Errorf("Retry-After = %q, want 60", ra)
		}
		for range 3 {
			e.call(http.MethodGet, e.u("/v1/me"), e.alice, nil, http.StatusOK, nil)
		}
		e.call(http.MethodPost, e.u("/v1/uploads"), e.member("bob", nil), nil, http.StatusCreated, nil)
	})
	t.Run("per IP", func(t *testing.T) {
		e := newEnv(t, config{userIPRate: 2})
		e.call(http.MethodGet, e.u("/v1/me"), e.alice, nil, http.StatusOK, nil)
		// The IP limit runs before authentication.
		e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/me")}), http.StatusUnauthorized, errcode.Unauthorized)
		resp := e.send(req{method: http.MethodGet, url: e.u("/v1/me"), token: e.alice})
		e.apiErr(resp, http.StatusTooManyRequests, errcode.RateLimited)
		if ra := resp.Header.Get("Retry-After"); ra != "30" {
			t.Errorf("Retry-After = %q, want 30", ra)
		}
	})
}

func TestMe(t *testing.T) {
	e := newEnv(t, config{})
	var me user.Me
	e.call(http.MethodGet, e.u("/v1/me"), e.alice, nil, http.StatusOK, &me)
	if me.Handle != "alice" || me.Admin || me.Source != auth.SourceAPIKey ||
		!slices.Equal(me.Scopes, auth.MemberScopes) {
		t.Errorf("me = %+v", me)
	}
	ro := e.member("alice", readOnly)
	var keys []user.APIKeyView
	e.call(http.MethodGet, e.u("/v1/me/keys"), ro, nil, http.StatusOK, &keys)
	if len(keys) != 2 {
		t.Fatalf("keys = %+v", keys)
	}
	var roScopes []string
	for _, k := range keys {
		if k.Prefix == "" || k.Label != "test" {
			t.Errorf("key = %+v", k)
		}
		if strings.HasPrefix(ro, user.KeyPrefix+k.Prefix+"_") {
			roScopes = k.Scopes
		}
	}
	if !slices.Equal(roScopes, readOnly) {
		t.Errorf("read-only key scopes = %v", roScopes)
	}

	e.admin("root")
	_, narrow := e.key(user.IssueKeyRequest{Handle: "root", Scopes: auth.MemberScopes})
	e.call(http.MethodGet, e.u("/v1/me"), narrow, nil, http.StatusOK, &me)
	if me.Role != "admin" || me.Admin {
		t.Errorf("me of an admin's member-scoped key: role %q, admin %t; want role admin, admin false", me.Role, me.Admin)
	}
}

func TestEdit(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo")

	var res artifact.EditResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/edit"), e.alice, artifact.EditBody{
		Path:  "./index.html",
		Label: "rename",
		Edits: []artifact.Edit{{OldText: "<h1>demo", NewText: "<h1>Demo"}},
	}, http.StatusOK, &res, "If-Match", `"1"`)
	if res.Version != 2 || res.Path != "index.html" || len(res.Edits) != 1 || res.Edits[0].Match != textedit.MatchExact ||
		res.Edits[0].StartLine != 1 || !strings.Contains(res.Edits[0].Excerpt, "|<h1>Demo</h1>") {
		t.Fatalf("edit = %+v", res)
	}
	if got := e.read(e.alice, "demo", "index.html", 0); got != "<h1>Demo</h1>" {
		t.Errorf("published index.html = %q", got)
	}

	resp := e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/demo/files/index.html?anchors=true"), token: e.alice})
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" ||
		string(body) != textedit.AnchorLines("<h1>Demo</h1>") || resp.Header.Get("Content-Security-Policy") == "" {
		t.Errorf("anchored read = %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}

	anchor := textedit.Anchor(1, "<h1>Demo</h1>")
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/edit"), e.alice, artifact.EditBody{
		Path: "index.html", ExpectedVersion: 2, Edits: []artifact.Edit{{Start: anchor, NewText: "<h1>Anchored</h1>"}},
	}, http.StatusOK, &res)
	if res.Version != 3 || res.Edits[0].Match != textedit.MatchAnchor {
		t.Errorf("anchor edit = %+v", res)
	}

	edit := func(r artifact.EditBody) *http.Response {
		return e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts/demo/edit"), token: e.alice,
			body: bytes.NewReader(mustJSON(t, r)), contentType: "application/json"})
	}
	e.apiErr(edit(artifact.EditBody{Path: "index.html", ExpectedVersion: 2,
		Edits: []artifact.Edit{{OldText: "Anchored", NewText: "x"}}}), http.StatusPreconditionFailed, errcode.VersionConflict)
	e.apiErr(edit(artifact.EditBody{Path: "index.html",
		Edits: []artifact.Edit{{Start: anchor, NewText: "x"}}}), http.StatusConflict, errcode.AnchorMismatch)
	e.apiErr(edit(artifact.EditBody{Path: "index.html",
		Edits: []artifact.Edit{{OldText: "<h2>", NewText: "x"}}}), http.StatusUnprocessableEntity, errcode.EditNotFound)
	e.apiErr(edit(artifact.EditBody{Path: "index.html",
		Edits: []artifact.Edit{{OldText: "h1", NewText: "h2"}}}), http.StatusUnprocessableEntity, errcode.EditAmbiguous)
	e.apiErr(edit(artifact.EditBody{Path: "missing.html",
		Edits: []artifact.Edit{{OldText: "a", NewText: "b"}}}), http.StatusNotFound, errcode.FileNotFound)

	e.call(http.MethodPut, e.u("/v1/artifacts/demo"), e.alice, artifact.UpdateBody{Files: []artifact.FileBody{
		{Path: "logo.png", Content: base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 0, 0xff}), Encoding: "base64"}}}, http.StatusOK, nil)
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/demo/files/logo.png?anchors=true"), token: e.alice}),
		http.StatusUnprocessableEntity, errcode.InvalidArgument)

	reader := e.member("rita", []string{auth.ScopeRead})
	e.apiErr(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts/demo/edit"), token: reader,
		body:        bytes.NewReader(mustJSON(t, artifact.EditBody{Path: "index.html", Edits: []artifact.Edit{{OldText: "h1", NewText: "h2", ReplaceAll: true}}})),
		contentType: "application/json"}), http.StatusForbidden, errcode.Forbidden)
}

func TestSkill(t *testing.T) {
	e := newEnv(t, config{user: httpapi.UserOptions{Skill: "---\nname: kazari\n---\n# Kazari\n"}})
	resp := e.send(req{method: http.MethodGet, url: e.u("/v1/skill"), token: e.alice})
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/markdown; charset=utf-8" ||
		string(body) != "---\nname: kazari\n---\n# Kazari\n" {
		t.Errorf("GET /v1/skill = %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	e.apiErr(e.send(req{method: http.MethodGet, url: e.u("/v1/skill")}), http.StatusUnauthorized, errcode.Unauthorized)

	none := newEnv(t, config{})
	none.apiErr(none.send(req{method: http.MethodGet, url: none.u("/v1/skill"), token: none.alice}), http.StatusNotFound, errcode.NotFound)
}

type recordedComments struct {
	httpapi.Comments
	ends *[]bool
}

func (c recordedComments) Answered(ctx context.Context, p auth.Principal, slug string, version int, threads []int) (*artifact.CommentReport, error) {
	*c.ends = append(*c.ends, ctx.Done() != nil)
	return c.Comments.Answered(ctx, p, slug, version, threads)
}

// The threads a version answers are resolved once the version is stored, on a
// context the end of the request does not end.
func TestAnsweredOutlivesItsRequest(t *testing.T) {
	var ends []bool
	e := newEnv(t, config{comments: func(c httpapi.Comments) httpapi.Comments { return recordedComments{c, &ends} }})
	e.create(e.alice, "demo")
	e.call(http.MethodPut, e.u("/v1/artifacts/demo"), e.alice,
		artifact.UpdateBody{Files: []artifact.FileBody{{Path: "index.html", Content: "<h1>two</h1>"}}}, http.StatusOK, nil)
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/edit"), e.alice,
		artifact.EditBody{Path: "index.html", Edits: []artifact.Edit{{OldText: "two", NewText: "three"}}}, http.StatusOK, nil)
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/publish"), e.alice, artifact.PublishBody{Version: 1}, http.StatusOK, nil)
	if diff := cmp.Diff([]bool{false, false, false}, ends); diff != "" {
		t.Errorf("whether the context of Answered can end, after an update, an edit and a publish (-want +got):\n%s", diff)
	}
}
