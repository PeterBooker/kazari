package review_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/httpapi"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/present"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

// surface serves review as Kazari does: its routes registered with the user API and its
// hooks on the artifact routes of the user and admin APIs, over real SQLite.
type surface struct {
	t       *testing.T
	ctx     context.Context
	db      *db.DB
	arts    *artifact.Service
	users   *user.Service
	svc     *review.Service
	userURL string
	admURL  string
	alice   string
}

func newSurface(t *testing.T, on bool) *surface {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	blobs, err := blob.NewFS(filepath.Join(dir, "blobs"), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return t0 }
	rec := audit.NewLog(db)
	var svc *review.Service
	arts, err := artifact.New(db, blobs, artifact.NoQuotas{}, rec, artifact.Options{Now: now, Review: on,
		OnVersion: func(ctx context.Context, slug string, version int) {
			if err := svc.Track(ctx, slug, version); err != nil {
				t.Errorf("Track(%s, %d): %v", slug, version, err)
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	users := user.New(db, rec, user.Options{Now: now, Argon2: user.Argon2{Memory: 64, Time: 1, Threads: 1}})
	svc = review.New(db, arts, rec, review.Options{Config: review.Config{Enabled: on}, Now: now})

	routes := &httpx.Registry{}
	review.Register(review.Deps{Service: svc}, routes, &mcpx.Registry{})
	hooks := review.APIHooks{Service: svc}
	links := present.Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }}
	userSrv := httptest.NewServer(httpapi.NewUserAPI(httpapi.UserDeps{
		Artifacts: arts, ShareLinks: artifact.NewShareLinks(arts), Users: users, Auth: users, Links: links,
		Uploads: upload.New(db, upload.Options{Dir: filepath.Join(dir, "uploads"), Now: now}),
		Routes:  routes, Comments: hooks,
		Writes: ratelimit.New(0, ratelimit.Options{Now: now, Scope: ratelimit.ScopeCredential}),
	}, httpapi.UserOptions{Now: now, TempDir: dir}))
	t.Cleanup(userSrv.Close)
	admSrv := httptest.NewServer(httpapi.NewAdminAPI(httpapi.AdminDeps{
		Artifacts: arts, Users: users, Auth: users, Audit: rec, Links: links, Comments: hooks,
	}, httpapi.AdminOptions{Now: now}))
	t.Cleanup(admSrv.Close)

	s := &surface{t: t, ctx: ctx, db: db, arts: arts, users: users, svc: svc, userURL: userSrv.URL, admURL: admSrv.URL}
	s.alice = s.member("alice", nil)
	return s
}

func (s *surface) u(path string) string { return s.userURL + path }
func (s *surface) a(path string) string { return s.admURL + path }

func (s *surface) member(handle string, scopes []string) string {
	s.t.Helper()
	return s.key(handle, user.RoleMember, scopes)
}

func (s *surface) admin(handle string) string {
	s.t.Helper()
	return s.key(handle, user.RoleAdmin, auth.AllScopes)
}

func (s *surface) key(handle string, role user.Role, scopes []string) string {
	s.t.Helper()
	if _, err := s.users.GetUser(s.ctx, handle); err != nil {
		if _, err := s.users.CreateUser(s.ctx, user.CreateUserRequest{Handle: handle, Role: role}); err != nil {
			s.t.Fatal(err)
		}
	}
	_, key, err := s.users.IssueKey(s.ctx, user.IssueKeyRequest{Handle: handle, Label: "test", Scopes: scopes})
	if err != nil {
		s.t.Fatal(err)
	}
	return key
}

func (s *surface) create(token, slug string, extra ...func(*api.CreateArtifactRequest)) api.PublishResult {
	s.t.Helper()
	r := api.CreateArtifactRequest{Slug: slug, Files: []api.FileInput{{Path: "index.html", Content: "<h1>" + slug + "</h1>"}}}
	for _, f := range extra {
		f(&r)
	}
	var out api.PublishResult
	s.call(http.MethodPost, s.u("/v1/artifacts"), token, r, http.StatusCreated, &out)
	return out
}

func (s *surface) jsonReq(method, url, token string, in any) *http.Response {
	s.t.Helper()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			s.t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	hr, err := http.NewRequestWithContext(s.ctx, method, url, body)
	if err != nil {
		s.t.Fatal(err)
	}
	if token != "" {
		hr.Header.Set("Authorization", "Bearer "+token)
	}
	if in != nil {
		hr.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (s *surface) call(method, url, token string, in any, want int, out any) *http.Response {
	s.t.Helper()
	return s.expect(s.jsonReq(method, url, token, in), want, out)
}

func (s *surface) expect(resp *http.Response, want int, out any) *http.Response {
	s.t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	if resp.StatusCode != want {
		s.t.Fatalf("%s %s: status %d, want %d; body %s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, want, raw)
	}
	if out != nil {
		reflect.ValueOf(out).Elem().SetZero() // decode into a clean value even when reused
		if err := json.Unmarshal(raw, out); err != nil {
			s.t.Fatalf("%s %s: decode %s: %v", resp.Request.Method, resp.Request.URL.Path, raw, err)
		}
	}
	return resp
}

func (s *surface) apiErr(resp *http.Response, status int, code string) wire.Error {
	s.t.Helper()
	var body wire.ErrorResponse
	s.expect(resp, status, &body)
	if body.Error.Code != code {
		s.t.Fatalf("%s %s: code %q, want %q (%s)", resp.Request.Method, resp.Request.URL.Path, body.Error.Code, code, body.Error.Message)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		s.t.Errorf("error Content-Type = %q", ct)
	}
	return body.Error
}
