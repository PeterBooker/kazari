package apiclient_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

type captured struct {
	method string
	path   string // escaped
	query  url.Values
	header http.Header
	body   []byte
}

func fakeServer(t *testing.T, status int, body string) (*httptest.Server, *captured) {
	t.Helper()
	got := &captured{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got = captured{method: r.Method, path: r.URL.EscapedPath(), query: r.URL.Query(), header: r.Header.Clone(), body: b}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func jsonEqual(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if len(got) == 0 && want == "" {
		return
	}
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("request body %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want body %q: %v", want, err)
	}
	if diff := cmp.Diff(w, g); diff != "" {
		t.Errorf("request body (-want +got):\n%s", diff)
	}
}

var t0 = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func TestClientEndpoints(t *testing.T) {
	art := artifact.View{Slug: "demo", Name: "Demo", URL: "https://demo.art.test", PublishedVersion: 2, LatestVersion: 2, CreatedAt: t0, UpdatedAt: t0}
	pub := artifact.PublishResult{URL: art.URL, Version: 2, Artifact: art}
	keys := []user.APIKeyView{{Prefix: "abc", Scopes: []string{"read"}, CreatedAt: t0}}

	tests := []struct {
		name    string
		call    func(ctx context.Context, c *apiclient.Client) (any, error)
		reply   string
		method  string
		path    string
		query   url.Values
		reqBody string
		header  map[string]string
		want    any
	}{
		{
			name: "create",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.Create(ctx, artifact.CreateBody{Slug: "demo", Files: []artifact.FileBody{{Path: "index.html", Content: "hi"}}})
			},
			reply:   mustJSON(t, pub),
			method:  "POST",
			path:    "/v1/artifacts",
			reqBody: `{"slug":"demo","files":[{"path":"index.html","content":"hi"}]}`,
			header:  map[string]string{"Content-Type": "application/json"},
			want:    &pub,
		},
		{
			name: "update json with expected version",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.Update(ctx, "demo", artifact.UpdateBody{Name: new("New"), ExpectedVersion: 1})
			},
			reply:   mustJSON(t, pub),
			method:  "PUT",
			path:    "/v1/artifacts/demo",
			reqBody: `{"name":"New","expected_version":1}`,
			header:  map[string]string{"If-Match": `"1"`},
			want:    &pub,
		},
		{
			name: "patch",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.Patch(ctx, "demo", artifact.UpdateBody{Metadata: map[string]*string{"a": new("1"), "b": nil}})
			},
			reply:   mustJSON(t, pub),
			method:  "PATCH",
			path:    "/v1/artifacts/demo",
			reqBody: `{"metadata":{"a":"1","b":null}}`,
			want:    &pub,
		},
		{
			name:   "get with files",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.Get(ctx, "demo", true) },
			reply:  mustJSON(t, artifact.Detail{Artifact: art}),
			method: "GET",
			path:   "/v1/artifacts/demo",
			query:  url.Values{"files": {"true"}},
			want:   &artifact.Detail{Artifact: art},
		},
		{
			name: "list params",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.List(ctx, apiclient.ListParams{Mine: "created", Metadata: map[string]string{"team": "web"}, Stale: "only", Deleted: "include", Cursor: "c1", Limit: 5})
			},
			reply:  `{"items":[` + mustJSON(t, art) + `],"next_cursor":"c2"}`,
			method: "GET",
			path:   "/v1/artifacts",
			query: url.Values{"mine": {"created"}, "metadata.team": {"web"}, "stale": {"only"},
				"deleted": {"include"}, "cursor": {"c1"}, "limit": {"5"}},
			want: &artifact.List{Items: []artifact.View{art}, NextCursor: "c2"},
		},
		{
			name:    "publish version",
			call:    func(ctx context.Context, c *apiclient.Client) (any, error) { return c.Publish(ctx, "demo", 1) },
			reply:   mustJSON(t, pub),
			method:  "POST",
			path:    "/v1/artifacts/demo/publish",
			reqBody: `{"version":1}`,
			want:    &pub,
		},
		{
			name:    "mark stale",
			call:    func(ctx context.Context, c *apiclient.Client) (any, error) { return c.MarkStale(ctx, "demo", "24h") },
			reply:   mustJSON(t, artifact.StaleResult{StaleAt: t0, ExpiresAt: t0.Add(24 * time.Hour), Artifact: art}),
			method:  "POST",
			path:    "/v1/artifacts/demo/stale",
			reqBody: `{"grace":"24h"}`,
			want:    &artifact.StaleResult{StaleAt: t0, ExpiresAt: t0.Add(24 * time.Hour), Artifact: art},
		},
		{
			name:   "unmark stale",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.UnmarkStale(ctx, "demo") },
			reply:  mustJSON(t, pub),
			method: "DELETE",
			path:   "/v1/artifacts/demo/stale",
			want:   &pub,
		},
		{
			name: "set visibility",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.SetVisibility(ctx, "demo", "unlisted")
			},
			reply:   mustJSON(t, pub),
			method:  "PATCH",
			path:    "/v1/artifacts/demo",
			reqBody: `{"visibility":"unlisted"}`,
			want:    &pub,
		},
		{
			name:   "hard delete",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return nil, c.Delete(ctx, "demo", true) },
			reply:  `{"ok":true}`,
			method: "DELETE",
			path:   "/v1/artifacts/demo",
			query:  url.Values{"hard": {"true"}},
		},
		{
			name:   "me",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.Me(ctx) },
			reply:  `{"handle":"peter","scopes":["read"],"quota_bytes":10}`,
			method: "GET",
			path:   "/v1/me",
			want:   &user.Me{Handle: "peter", Scopes: []string{"read"}, QuotaBytes: 10},
		},
		{
			name:   "my keys bare array",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.MyKeys(ctx) },
			reply:  mustJSON(t, keys),
			method: "GET",
			path:   "/v1/me/keys",
			want:   keys,
		},
		{
			name:   "my keys enveloped",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.MyKeys(ctx) },
			reply:  `{"keys":` + mustJSON(t, keys) + `}`,
			method: "GET",
			path:   "/v1/me/keys",
			want:   keys,
		},
		{
			name:   "list users",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.ListUsers(ctx) },
			reply:  `{"users":[{"handle":"ann","role":"admin","quota_bytes":0,"created_at":"2026-10-01T12:00:00Z"}]}`,
			method: "GET",
			path:   "/v1/users",
			query:  url.Values{"limit": {"1000"}},
			want:   []user.View{{Handle: "ann", Role: "admin", CreatedAt: t0}},
		},
		{
			name:   "list users of a server without pages",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.ListUsers(ctx) },
			reply:  `[{"handle":"ann","role":"admin","quota_bytes":0,"created_at":"2026-10-01T12:00:00Z"}]`,
			method: "GET",
			path:   "/v1/users",
			query:  url.Values{"limit": {"1000"}},
			want:   []user.View{{Handle: "ann", Role: "admin", CreatedAt: t0}},
		},
		{
			name: "create user",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.CreateUser(ctx, user.CreateBody{Handle: "ann", QuotaBytes: new(int64(1024))})
			},
			reply:   `{"handle":"ann","role":"member","quota_bytes":1024,"created_at":"2026-10-01T12:00:00Z"}`,
			method:  "POST",
			path:    "/v1/users",
			reqBody: `{"handle":"ann","quota_bytes":1024}`,
			want:    &user.View{Handle: "ann", Role: "member", QuotaBytes: 1024, CreatedAt: t0},
		},
		{
			name: "update user",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.UpdateUser(ctx, "ann", user.UpdateBody{Disabled: new(true)})
			},
			reply:   `{"handle":"ann","role":"member","quota_bytes":0,"created_at":"2026-10-01T12:00:00Z"}`,
			method:  "PATCH",
			path:    "/v1/users/ann",
			reqBody: `{"disabled":true}`,
			want:    &user.View{Handle: "ann", Role: "member", CreatedAt: t0},
		},
		{
			name:   "list keys",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.ListKeys(ctx, "ann") },
			reply:  mustJSON(t, keys),
			method: "GET",
			path:   "/v1/users/ann/keys",
			want:   keys,
		},
		{
			name: "issue key",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.IssueKey(ctx, "ann", user.IssueKeyBody{Label: "ci", Scopes: []string{"read"}, ExpiresIn: "720h"})
			},
			reply:   `{"key":"kzk_abc_secret","api_key":` + mustJSON(t, keys[0]) + `}`,
			method:  "POST",
			path:    "/v1/users/ann/keys",
			reqBody: `{"label":"ci","scopes":["read"],"expires_in":"720h"}`,
			want:    &user.IssuedKey{Key: "kzk_abc_secret", APIKey: keys[0]},
		},
		{
			name: "revoke key",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return nil, c.RevokeKey(ctx, "ann", "abc")
			},
			reply:  `{"ok":true}`,
			method: "DELETE",
			path:   "/v1/users/ann/keys/abc",
		},
		{
			name: "admin list artifacts",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.AdminListArtifacts(ctx, apiclient.ListParams{Limit: 2})
			},
			reply:  `{"items":[]}`,
			method: "GET",
			path:   "/v1/artifacts",
			query:  url.Values{"limit": {"2"}},
			want:   &artifact.List{Items: []artifact.View{}},
		},
		{
			name:    "transfer",
			call:    func(ctx context.Context, c *apiclient.Client) (any, error) { return c.Transfer(ctx, "demo", "ann") },
			reply:   mustJSON(t, art),
			method:  "POST",
			path:    "/v1/artifacts/demo/transfer",
			reqBody: `{"owner":"ann"}`,
			want:    &art,
		},
		{
			name:   "hide",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.Hide(ctx, "demo") },
			reply:  mustJSON(t, art),
			method: "POST",
			path:   "/v1/artifacts/demo/hide",
			want:   &art,
		},
		{
			name:   "settings",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.Settings(ctx) },
			reply:  `{"server":{"base_domain":"art.test"}}`,
			method: "GET",
			path:   "/v1/settings",
			want:   map[string]any{"server": map[string]any{"base_domain": "art.test"}},
		},
		{
			name:   "jobs",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.Jobs(ctx) },
			reply:  `[{"name":"gc","every":"1h0m0s","running":false}]`,
			method: "GET",
			path:   "/v1/jobs",
			want:   []scheduler.JobStatusView{{Name: "gc", Every: "1h0m0s"}},
		},
		{
			name:   "run job",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return nil, c.RunJob(ctx, "gc") },
			reply:  `{"ok":true}`,
			method: "POST",
			path:   "/v1/jobs/gc/run",
		},
		{
			name: "audit",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.Audit(ctx, apiclient.AuditParams{Since: "2026-10-01T00:00:00Z", Until: "2026-10-02T00:00:00Z", Slug: "demo",
					Actor: "ann", Actions: []string{"artifact.", "key.issue"}, Cursor: "c1", Limit: 10})
			},
			reply:  `{"events":[{"at":"2026-10-01T12:00:00Z","actor":"ann","action":"create","slug":"demo"}],"next_cursor":"c2"}`,
			method: "GET",
			path:   "/v1/audit",
			query: url.Values{"since": {"2026-10-01T00:00:00Z"}, "until": {"2026-10-02T00:00:00Z"}, "slug": {"demo"},
				"actor": {"ann"}, "action": {"artifact.", "key.issue"}, "cursor": {"c1"}, "limit": {"10"}},
			want: &audit.PageView{Events: []audit.EventView{{At: t0, Actor: "ann", Action: "create", Slug: "demo"}}, NextCursor: "c2"},
		},
		{
			name: "audit unfiltered",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.Audit(ctx, apiclient.AuditParams{})
			},
			reply:  `{"events":[]}`,
			method: "GET",
			path:   "/v1/audit",
			want:   &audit.PageView{Events: []audit.EventView{}},
		},
		{
			name:    "transfer all",
			call:    func(ctx context.Context, c *apiclient.Client) (any, error) { return c.TransferAll(ctx, "ann", "bob") },
			reply:   `{"transferred":["demo"]}`,
			method:  "POST",
			path:    "/v1/users/ann/transfer",
			reqBody: `{"owner":"bob"}`,
			want:    &artifact.Transferred{Transferred: []string{"demo"}},
		},
		{
			name: "link identity",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return nil, c.LinkIdentity(ctx, "ann", user.IdentityBody{Issuer: "https://idp.test", Subject: "sub-1", Email: "ann@x.test"})
			},
			method:  "POST",
			path:    "/v1/users/ann/identities",
			reqBody: `{"issuer":"https://idp.test","subject":"sub-1","email":"ann@x.test"}`,
		},
		{
			name: "unlink identity",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return nil, c.UnlinkIdentity(ctx, "ann", "https://idp.test", "sub-1")
			},
			method:  "POST",
			path:    "/v1/users/ann/identities/unlink",
			reqBody: `{"issuer":"https://idp.test","subject":"sub-1"}`,
		},
		{
			name: "list filtered",
			call: func(ctx context.Context, c *apiclient.Client) (any, error) {
				return c.List(ctx, apiclient.ListParams{Search: "q3 report", Visibility: "members"})
			},
			reply:  `{"items":[]}`,
			method: "GET",
			path:   "/v1/artifacts",
			query:  url.Values{"q": {"q3 report"}, "visibility": {"members"}},
			want:   &artifact.List{Items: []artifact.View{}},
		},
		{
			name:   "health",
			call:   func(ctx context.Context, c *apiclient.Client) (any, error) { return c.Health(ctx) },
			reply:  `{"status":"ok","version":"1.0"}`,
			method: "GET",
			path:   "/v1/health",
			want:   &wire.Health{Status: "ok", Version: "1.0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, got := fakeServer(t, http.StatusOK, tt.reply)
			c := apiclient.New(srv.URL+"/", "tok", apiclient.Options{HTTP: srv.Client()})
			res, err := tt.call(t.Context(), c)
			if err != nil {
				t.Fatalf("call: %v", err)
			}
			if got.method != tt.method || got.path != tt.path {
				t.Errorf("request = %s %s, want %s %s", got.method, got.path, tt.method, tt.path)
			}
			wantQuery := tt.query
			if wantQuery == nil {
				wantQuery = url.Values{}
			}
			if diff := cmp.Diff(wantQuery, got.query); diff != "" {
				t.Errorf("query (-want +got):\n%s", diff)
			}
			jsonEqual(t, got.body, tt.reqBody)
			if h := got.header.Get("Authorization"); h != "Bearer tok" {
				t.Errorf("Authorization = %q", h)
			}
			if h := got.header.Get("Accept"); h != "application/json" {
				t.Errorf("Accept = %q", h)
			}
			if h := got.header.Get("User-Agent"); !strings.HasPrefix(h, "kazari-cli/") {
				t.Errorf("User-Agent = %q", h)
			}
			for k, v := range tt.header {
				if h := got.header.Get(k); h != v {
					t.Errorf("%s = %q, want %q", k, h, v)
				}
			}
			if tt.want == nil {
				return
			}
			if diff := cmp.Diff(tt.want, res); diff != "" {
				t.Errorf("result (-want +got):\n%s", diff)
			}
		})
	}
}

func TestClientNoTokenNoAuthorization(t *testing.T) {
	srv, got := fakeServer(t, http.StatusOK, `{"status":"ok"}`)
	if _, err := apiclient.New(srv.URL, "", apiclient.Options{}).Health(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h, ok := got.header["Authorization"]; ok {
		t.Errorf("Authorization sent without a token: %q", h)
	}
}

func TestClientErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   apiclient.HTTPError
	}{
		{"api error", 409, `{"error":{"code":"slug_taken","message":"slug demo is taken"}}`,
			apiclient.HTTPError{Status: 409, Err: wire.Error{Code: "slug_taken", Message: "slug demo is taken"}}},
		{"offset mismatch", 409, `{"error":{"code":"upload_offset_mismatch","message":"bad offset","current":12}}`,
			apiclient.HTTPError{Status: 409, Err: wire.Error{Code: "upload_offset_mismatch", Message: "bad offset", Current: new(int64(12))}}},
		{"plain text", 502, "  bad gateway\n", apiclient.HTTPError{Status: 502, Err: wire.Error{Code: "http_502", Message: "HTTP 502 Bad Gateway from {url}: bad gateway"}}},
		{"empty", 503, "", apiclient.HTTPError{Status: 503, Err: wire.Error{Code: "http_503", Message: "HTTP 503 Service Unavailable from {url}"}}},
		{"json without code", 400, `{"oops":1}`, apiclient.HTTPError{Status: 400, Err: wire.Error{Code: "http_400", Message: `HTTP 400 Bad Request from {url}: {"oops":1}`}}},
		{"html page", 500, "<!doctype html><title>oops</title>\n<p>broken</p>", apiclient.HTTPError{Status: 500, Err: wire.Error{Code: "http_500",
			Message: "{url} answered HTTP 500 Internal Server Error, which is not the Kazari API; it is usually https://api.<base>"}}},
		{"no such route", 404, "404 page not found\n", apiclient.HTTPError{Status: 404, Err: wire.Error{Code: "http_404",
			Message: "{url} answered HTTP 404 Not Found, which is not the Kazari API; it is usually https://api.<base>"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := fakeServer(t, tt.status, tt.body)
			tt.want.Err.Message = strings.NewReplacer("{url}", srv.URL, "{host}", strings.TrimPrefix(srv.URL, "http://")).Replace(tt.want.Err.Message)
			c := apiclient.New(srv.URL, "tok", apiclient.Options{Sleep: func(context.Context, time.Duration) error { return nil }})
			_, err := c.Get(t.Context(), "demo", false)
			he, ok := errors.AsType[*apiclient.HTTPError](err)
			if !ok {
				t.Fatalf("err = %v (%T), want *apiclient.HTTPError", err, err)
			}
			if diff := cmp.Diff(tt.want, *he); diff != "" {
				t.Errorf("error (-want +got):\n%s", diff)
			}
			if ae, ok := errors.AsType[*wire.Error](err); !ok || ae.Code != tt.want.Err.Code {
				t.Errorf("errors.As wire.Error = %v", ae)
			}
			if !apiclient.IsCode(err, tt.want.Err.Code) {
				t.Errorf("apiclient.IsCode(%q) = false", tt.want.Err.Code)
			}
		})
	}
}

func TestReadFile(t *testing.T) {
	var gotPath string
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.EscapedPath(), r.URL.Query()
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte{0x89, 'P', 'N', 'G'})
	}))
	defer srv.Close()
	body, ct, err := apiclient.New(srv.URL, "tok", apiclient.Options{}).ReadFile(t.Context(), "demo", "img/a b.png", 3, false)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	b, _ := io.ReadAll(body)
	if string(b) != "\x89PNG" || ct != "image/png" {
		t.Errorf("got %q %q", b, ct)
	}
	if gotPath != "/v1/artifacts/demo/files/img/a%20b.png" || gotQuery.Get("version") != "3" {
		t.Errorf("request %s ?%s", gotPath, gotQuery.Encode())
	}
}

type bundleRequest struct {
	method, path string
	header       http.Header
	manifest     map[string]any
	bundleType   string
	files        map[string]string
}

func decodeBundleRequest(t *testing.T, r *http.Request) bundleRequest {
	t.Helper()
	out := bundleRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), files: map[string]string{}}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		return out
	}
	mr, err := r.MultipartReader()
	if err != nil {
		t.Errorf("multipart: %v", err)
		return out
	}
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("next part: %v", err)
			return out
		}
		switch p.FormName() {
		case "manifest":
			if err := json.NewDecoder(p).Decode(&out.manifest); err != nil {
				t.Errorf("manifest: %v", err)
			}
		case "bundle":
			out.bundleType = p.Header.Get("Content-Type")
			out.files = readTarGz(t, p)
		default:
			t.Errorf("unexpected part %q", p.FormName())
		}
	}
	return out
}

func readTarGz(t *testing.T, r io.Reader) map[string]string {
	t.Helper()
	files := map[string]string{}
	zr, err := gzip.NewReader(r)
	if err != nil {
		t.Errorf("gzip: %v", err)
		return files
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("tar: %v", err)
			return files
		}
		b, _ := io.ReadAll(tr)
		files[h.Name] = string(b)
	}
	return files
}

func TestCreateAndUpdateBundle(t *testing.T) {
	files := map[string]string{"index.html": "<h1>hi</h1>", "css/a.css": "a{}"}
	var got bundleRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = decodeBundleRequest(t, r)
		io.WriteString(w, `{"url":"https://demo.art.test","version":1}`)
	}))
	defer srv.Close()
	c := apiclient.New(srv.URL, "tok", apiclient.Options{})

	bundle := tarGz(t, files)
	res, err := c.CreateBundle(t.Context(), artifact.CreateManifest{Slug: "demo", Label: "first"}, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if res.URL != "https://demo.art.test" || got.method != "POST" || got.path != "/v1/artifacts" {
		t.Errorf("res %+v, request %s %s", res, got.method, got.path)
	}
	if diff := cmp.Diff(map[string]any{"slug": "demo", "label": "first"}, got.manifest); diff != "" {
		t.Errorf("manifest (-want +got):\n%s", diff)
	}
	if got.bundleType != "application/gzip" {
		t.Errorf("bundle Content-Type = %q", got.bundleType)
	}
	wantFiles := map[string]string{"index.html": "<h1>hi</h1>", "css/a.css": "a{}"}
	if diff := cmp.Diff(wantFiles, got.files); diff != "" {
		t.Errorf("bundle (-want +got):\n%s", diff)
	}
	if got.header.Get("If-Match") != "" {
		t.Errorf("If-Match on create: %q", got.header.Get("If-Match"))
	}

	bundle = tarGz(t, files)
	_, err = c.UpdateBundle(t.Context(), "demo", artifact.UpdateBody{ExpectedVersion: 4,
		Files: []artifact.FileBody{{Path: "old.html", Delete: true}}}, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if got.method != "PUT" || got.path != "/v1/artifacts/demo" || got.header.Get("If-Match") != `"4"` {
		t.Errorf("request %s %s If-Match %q", got.method, got.path, got.header.Get("If-Match"))
	}
	wantManifest := map[string]any{"expected_version": 4.0, "files": []any{map[string]any{"path": "old.html", "delete": true}}}
	if diff := cmp.Diff(wantManifest, got.manifest); diff != "" {
		t.Errorf("manifest (-want +got):\n%s", diff)
	}
}

func TestCreateBundleEarlyError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		io.WriteString(w, `{"error":{"code":"too_large","message":"bundle over 1 MiB"}}`)
	}))
	defer srv.Close()
	_, err := apiclient.New(srv.URL, "tok", apiclient.Options{}).CreateBundle(t.Context(), artifact.CreateManifest{Slug: "demo"},
		io.LimitReader(zeroReader{}, 1<<20))
	if !apiclient.IsCode(err, errcode.TooLarge) {
		t.Fatalf("err = %v, want too_large", err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func tarGz(t *testing.T, files map[string]string) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(files[name])), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}
