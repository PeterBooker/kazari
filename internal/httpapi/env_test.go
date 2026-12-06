package httpapi_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/fetch"
	"github.com/PeterBooker/kazari/internal/httpapi"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/snapshot"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
	"github.com/PeterBooker/kazari/internal/wire"
)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

var t0 = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

const adminToken = "admin-secret"

type config struct {
	artifact  artifact.Options
	noReview  bool
	upload    upload.Options
	user      httpapi.UserOptions
	admin     httpapi.AdminOptions
	grants    httpapi.GrantStore
	writeRate int
	// auth is tried before the API keys, as OAuth is.
	auth      auth.Authenticator
	maxKeyTTL time.Duration
	maxKeys   int
	local     bool
	empty     bool
	sessions  httpapi.Sessions
	backup    httpapi.BackupWriter
	ready     httpapi.ReadyChecker
	updates   httpapi.Updates
	noViews   bool
	// adminRoutes are a feature's, added to the admin API.
	adminRoutes []httpx.Route
	analytics   views.Config
	// IP rates are per minute; 0 is none, as tests make many requests from one IP.
	userIPRate, adminIPRate int
}

type env struct {
	t       *testing.T
	ctx     context.Context
	art     *artifact.Service
	blobs   *blob.FS
	users   *user.Service
	uploads *upload.Service
	jobRuns *atomic.Int32
	views   *views.Recorder // nil with noViews
	userURL string
	admURL  string
	alice   string
}

func newEnv(t *testing.T, c config) *env {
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

	c.artifact.Now = now
	c.artifact.Review = !c.noReview
	var comments *review.Service
	c.artifact.OnVersion = func(ctx context.Context, slug string, version int) {
		if err := comments.Track(ctx, slug, version); err != nil {
			t.Errorf("Track(%s, %d): %v", slug, version, err)
		}
	}
	// Loopback is allowed so tests can fetch from httptest servers.
	fc := fetch.New(fetch.Options{Transport: http.DefaultTransport, Dir: dir})
	c.artifact.Pages = snapshot.New(fc, snapshot.Options{})
	art, err := artifact.New(db, blobs, artifact.NoQuotas{}, rec, c.artifact)
	if err != nil {
		t.Fatal(err)
	}
	c.upload.Dir = filepath.Join(dir, "uploads")
	c.upload.Now = now
	uploads := upload.New(db, c.upload)
	users := user.New(db, rec, user.Options{Now: now, MaxKeyTTL: c.maxKeyTTL, MaxKeys: c.maxKeys,
		LocalAccounts: c.local,
		// The real parameters cost 64 MiB a hash.
		Argon2: user.Argon2{Memory: 64, Time: 1, Threads: 1}})
	var authn auth.Authenticator = users
	if c.auth != nil {
		authn = auth.Chain(c.auth, users)
	}

	var runs atomic.Int32
	jobs := scheduler.New(scheduler.Options{Now: now}, scheduler.Job{
		Name:  "count",
		Every: time.Hour,
		Run:   func(context.Context) error { runs.Add(1); return nil },
	})
	links := artifact.Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }}
	var (
		viewSvc *views.Service
		viewRec *views.Recorder
	)
	if !c.noViews {
		viewSvc = views.New(db, views.Options{Config: c.analytics, Now: now})
		viewRec = views.NewRecorder(db, views.RecorderOptions{Readers: true, Now: now})
	}

	c.admin.AdminToken = adminToken
	c.admin.Now = now
	c.user.TempDir = dir
	c.user.Now = now
	reviewOpts := review.Options{Enabled: !c.noReview, Now: now}
	comments = review.New(db, art, rec, reviewOpts)
	routes := &httpx.Registry{}
	review.Register(review.Deps{Service: comments}, routes, &mcpx.Registry{})
	routes.AddAdmin(c.adminRoutes...)
	userSrv := httptest.NewServer(httpapi.NewUserAPI(httpapi.UserDeps{
		Artifacts: art, ShareLinks: artifact.NewShareLinks(art), Uploads: uploads, Users: users, Auth: authn, Links: links,
		Routes: routes, Comments: review.APIHooks{Service: comments},
		Writes: ratelimit.New(c.writeRate, ratelimit.Options{Now: now, Scope: ratelimit.ScopeCredential}), Fetch: fc,
		IPs: ratelimit.New(c.userIPRate, ratelimit.Options{Now: now, Scope: ratelimit.ScopeIP}),
	}, c.user))
	t.Cleanup(userSrv.Close)
	admSrv := httptest.NewServer(httpapi.NewAdminAPI(httpapi.AdminDeps{
		Comments:  review.APIHooks{Service: comments},
		Artifacts: art,
		Users:     users,
		Auth:      users,
		Audit:     rec,
		Jobs:      jobs,
		Grants:    c.grants,
		Sessions:  c.sessions,
		Backup:    c.backup,
		Ready:     c.ready,
		Updates:   c.updates,
		Settings:  func() map[string]any { return map[string]any{"base_domain": "art.test", "admin_token": "***"} },
		Metrics: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "kazari_up 1\n")
		}),
		Views:  viewSvc,
		Routes: routes,
		Links:  links,
		IPs:    ratelimit.New(c.adminIPRate, ratelimit.Options{Now: now, Scope: ratelimit.ScopeIP}),
	}, c.admin))
	t.Cleanup(admSrv.Close)

	e := &env{t: t, ctx: ctx, art: art, blobs: blobs, users: users, uploads: uploads, jobRuns: &runs, views: viewRec,
		userURL: userSrv.URL, admURL: admSrv.URL}
	if !c.empty {
		e.alice = e.member("alice", nil)
	}
	return e
}

func (e *env) key(req user.IssueKeyRequest) (*user.APIKey, string) {
	e.t.Helper()
	if _, err := e.users.GetUser(e.ctx, req.Handle); err != nil {
		if _, err := e.users.CreateUser(e.ctx, user.CreateUserRequest{Handle: req.Handle}); err != nil {
			e.t.Fatal(err)
		}
	}
	k, key, err := e.users.IssueKey(e.ctx, req)
	if err != nil {
		e.t.Fatal(err)
	}
	return k, key
}

func (e *env) member(handle string, scopes []string) string {
	e.t.Helper()
	if _, err := e.users.GetUser(e.ctx, handle); err != nil {
		if _, err := e.users.CreateUser(e.ctx, user.CreateUserRequest{Handle: handle}); err != nil {
			e.t.Fatal(err)
		}
	}
	_, key, err := e.users.IssueKey(e.ctx, user.IssueKeyRequest{Handle: handle, Label: "test", Scopes: scopes})
	if err != nil {
		e.t.Fatal(err)
	}
	return key
}

type req struct {
	method, url, token string
	body               io.Reader
	contentType        string
	header             map[string]string
}

func (e *env) send(r req) *http.Response {
	e.t.Helper()
	hr, err := http.NewRequestWithContext(e.ctx, r.method, r.url, r.body)
	if err != nil {
		e.t.Fatal(err)
	}
	if r.token != "" {
		hr.Header.Set("Authorization", "Bearer "+r.token)
	}
	if r.contentType != "" {
		hr.Header.Set("Content-Type", r.contentType)
	}
	for k, v := range r.header {
		hr.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (e *env) call(method, url, token string, in any, want int, out any, header ...string) *http.Response {
	e.t.Helper()
	var body io.Reader
	ct := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			e.t.Fatal(err)
		}
		body, ct = bytes.NewReader(b), "application/json"
	}
	h := map[string]string{}
	for i := 0; i+1 < len(header); i += 2 {
		h[header[i]] = header[i+1]
	}
	resp := e.send(req{method: method, url: url, token: token, body: body, contentType: ct, header: h})
	return e.expect(resp, want, out)
}

func (e *env) expect(resp *http.Response, want int, out any) *http.Response {
	e.t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	if resp.StatusCode != want {
		e.t.Fatalf("%s %s: status %d, want %d; body %s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, want, raw)
	}
	if out != nil {
		reflect.ValueOf(out).Elem().SetZero() // decode into a clean value even when reused
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("%s %s: decode %s: %v", resp.Request.Method, resp.Request.URL.Path, raw, err)
		}
	}
	return resp
}

func (e *env) apiErr(resp *http.Response, status int, code string) wire.Error {
	e.t.Helper()
	var body wire.ErrorResponse
	e.expect(resp, status, &body)
	if body.Error.Code != code {
		e.t.Fatalf("%s %s: code %q, want %q (%s)", resp.Request.Method, resp.Request.URL.Path, body.Error.Code, code, body.Error.Message)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		e.t.Errorf("error Content-Type = %q", ct)
	}
	return body.Error
}

func (e *env) with(t *testing.T) *env {
	t.Helper()
	c := *e
	c.t = t
	return &c
}

func (e *env) u(path string) string { return e.userURL + path }
func (e *env) a(path string) string { return e.admURL + path }

func (e *env) create(token, slug string, extra ...func(*artifact.CreateBody)) artifact.PublishResult {
	e.t.Helper()
	r := artifact.CreateBody{Slug: slug, Files: []artifact.FileBody{{Path: "index.html", Content: "<h1>" + slug + "</h1>"}}}
	for _, f := range extra {
		f(&r)
	}
	var out artifact.PublishResult
	e.call(http.MethodPost, e.u("/v1/artifacts"), token, r, http.StatusCreated, &out)
	return out
}

func (e *env) read(token, slug, path string, version int) string {
	e.t.Helper()
	url := e.u("/v1/artifacts/" + slug + "/files/" + path)
	if version > 0 {
		url += "?version=" + strconv.Itoa(version)
	}
	resp := e.send(req{method: http.MethodGet, url: url, token: token})
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		e.t.Fatalf("read %s/%s: status %d: %s", slug, path, resp.StatusCode, b)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

type tarEntry struct {
	name   string
	body   string
	typ    byte
	linkTo string
}

func tarGz(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, en := range entries {
		typ := en.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: en.name, Typeflag: typ, Mode: 0o644, Linkname: en.linkTo}
		if typ == tar.TypeReg {
			hdr.Size = int64(len(en.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := io.WriteString(tw, en.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type part struct {
	name string
	body []byte
}

func multipartBody(t *testing.T, parts ...part) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="`+p.name+`"`)
		w, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(p.body)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

var readOnly = []string{auth.ScopeRead}

func httptestServer(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func userReq(handle, role string) user.CreateUserRequest {
	return user.CreateUserRequest{Handle: handle, Role: user.Role(role)}
}
