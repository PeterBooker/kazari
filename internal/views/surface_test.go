package views_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/httpapi"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
	"github.com/PeterBooker/kazari/internal/wire"
)

var surfaceT0 = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

const adminToken = "admin-secret"

// surface serves views as Kazari does: its routes registered with the user and admin
// APIs, over real SQLite; with analytics off svc and rec are nil.
type surface struct {
	t       *testing.T
	ctx     context.Context
	db      *db.DB
	arts    *artifact.Service
	users   *user.Service
	svc     *views.Service
	rec     *views.Recorder
	tools   *mcpx.Registry
	jobs    *scheduler.Registry
	userURL string
	admURL  string
	alice   string
}

// newSurface turns analytics on with cfg, or leaves it off with nil.
func newSurface(t *testing.T, cfg *views.Config) *surface {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	emptyDB.Copy(t, path)
	d, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	blobs, err := blob.NewFS(filepath.Join(dir, "blobs"), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return surfaceT0 }
	rec := audit.NewLog(d)
	arts, err := artifact.New(d, blobs, artifact.NoQuotas{}, rec, artifact.Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	users := user.New(d, rec, user.Options{Now: now, Argon2: user.Argon2{Memory: 64, Time: 1, Threads: 1}})
	s := &surface{t: t, ctx: ctx, db: d, arts: arts, users: users, tools: &mcpx.Registry{}, jobs: &scheduler.Registry{}}
	if cfg != nil {
		s.svc = views.New(d, arts, views.Options{Config: *cfg, Now: now})
		s.rec = views.NewRecorder(d, views.RecorderOptions{Config: *cfg, Now: now})
	}

	routes := &httpx.Registry{}
	views.Register(views.Deps{Service: s.svc, Recorder: s.rec}, routes, s.tools, s.jobs)
	links := artifact.Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }}
	userSrv := httptest.NewServer(httpapi.NewUserAPI(httpapi.UserDeps{
		Artifacts: arts, ShareLinks: artifact.NewShareLinks(arts), Users: users, Auth: users, Links: links,
		Uploads: upload.New(d, upload.Options{Dir: filepath.Join(dir, "uploads"), Now: now}),
		Routes:  routes,
		Writes:  ratelimit.New(0, ratelimit.Options{Now: now, Scope: ratelimit.ScopeCredential}),
	}, httpapi.UserOptions{Now: now, TempDir: dir}))
	t.Cleanup(userSrv.Close)
	admSrv := httptest.NewServer(httpapi.NewAdminAPI(httpapi.AdminDeps{
		Artifacts: arts, Users: users, Auth: users, Audit: rec, Links: links, Routes: routes,
	}, httpapi.AdminOptions{AdminToken: adminToken, Now: now}))
	t.Cleanup(admSrv.Close)

	s.userURL, s.admURL = userSrv.URL, admSrv.URL
	s.alice = s.member("alice")
	return s
}

func (s *surface) u(path string) string { return s.userURL + path }
func (s *surface) a(path string) string { return s.admURL + path }

func (s *surface) member(handle string) string {
	s.t.Helper()
	return s.key(handle, user.RoleMember, nil)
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

func (s *surface) create(owner, slug string) {
	s.t.Helper()
	if _, _, err := s.arts.Create(s.ctx, artifact.Actor{Handle: owner}, artifact.CreateRequest{Slug: slug,
		Files: []artifact.FileInput{{Path: "index.html", Content: strings.NewReader("<h1>" + slug + "</h1>")}}}); err != nil {
		s.t.Fatalf("create %s: %v", slug, err)
	}
}

// view counts a page load of slug, as the site offers one.
func (s *surface) view(slug string, a gate.Access, ip string) {
	s.t.Helper()
	p, err := s.arts.ResolvePublished(s.ctx, slug)
	if err != nil {
		s.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "https://"+slug+".art.test/", nil)
	r.Header.Set("Sec-Fetch-Dest", "document")
	r.Header.Set("User-Agent", "Firefox")
	s.rec.Record(r, views.Hit{ArtifactID: p.ArtifactID, Path: "index.html", Version: p.VersionNumber, Access: a, IP: ip, UA: "Firefox"})
}

func (s *surface) flush() {
	s.t.Helper()
	if err := s.rec.Flush(s.ctx); err != nil {
		s.t.Fatalf("Flush: %v", err)
	}
}

func (s *surface) get(url, token string) *http.Response {
	s.t.Helper()
	hr, err := http.NewRequestWithContext(s.ctx, http.MethodGet, url, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	if token != "" {
		hr.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (s *surface) call(url, token string, want int, out any) {
	s.t.Helper()
	s.expect(s.get(url, token), want, out)
}

func (s *surface) expect(resp *http.Response, want int, out any) {
	s.t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	if resp.StatusCode != want {
		s.t.Fatalf("GET %s: status %d, want %d; body %s", resp.Request.URL.RequestURI(), resp.StatusCode, want, raw)
	}
	if out != nil {
		reflect.ValueOf(out).Elem().SetZero()
		if err := json.Unmarshal(raw, out); err != nil {
			s.t.Fatalf("GET %s: decode %s: %v", resp.Request.URL.RequestURI(), raw, err)
		}
	}
}

func (s *surface) apiErr(url, token string, status int, code string) {
	s.t.Helper()
	var body wire.ErrorResponse
	s.expect(s.get(url, token), status, &body)
	if body.Error.Code != code {
		s.t.Errorf("GET %s: code %q, want %q (%s)", url, body.Error.Code, code, body.Error.Message)
	}
}
