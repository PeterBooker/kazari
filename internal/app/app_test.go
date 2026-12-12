package app_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

const adminToken = "test-admin"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func testConfig(t testing.TB) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.BaseDomain = "localhost"
	cfg.DataDir = t.TempDir()
	cfg.ExternalScheme = "http"
	cfg.Listen = config.Listen{HTTP: "127.0.0.1:0", ProxyMode: true, ClientIPHeader: cfg.Listen.ClientIPHeader}
	cfg.Auth.AdminToken = adminToken
	cfg.Limits.MaxVersionBytes = 4 * units.MiB
	cfg.Limits.MaxFileBytes = 2 * units.MiB
	cfg.Limits.MaxChunkBytes = 1 * units.MiB
	cfg.Lifecycle = artifact.Lifecycle{
		DefaultGrace: units.Duration(14 * 24 * time.Hour),
		Retention:    units.Duration(30 * 24 * time.Hour),
		Tombstone:    units.Duration(90 * 24 * time.Hour),
		// Never due: the tests trigger jobs through the admin API.
		SweepInterval: units.Duration(1000 * time.Hour),
		GCInterval:    units.Duration(1000 * time.Hour),
	}
	return cfg
}

var testStart = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

// The real parameters cost 64 MiB a hash.
var cheapArgon2 = user.Argon2{Memory: 64, Time: 1, Threads: 1}

type instance struct {
	app   *app.App
	clock *clock
	stop  context.CancelFunc
	done  chan error
}

func start(t testing.TB, cfg config.Config) *instance {
	t.Helper()
	return startWith(t, cfg, app.Options{})
}

func startWith(t testing.TB, cfg config.Config, opts app.Options) *instance {
	t.Helper()
	// Far cheaper than migrating; tests calling app.New themselves still start empty.
	if _, err := os.Stat(cfg.DBPath()); errors.Is(err, fs.ErrNotExist) {
		emptyDB.Copy(t, cfg.DBPath())
	}
	clk := &clock{t: testStart}
	ctx, cancel := context.WithCancel(context.Background())
	opts.Now = clk.Now
	if opts.Logger == nil {
		opts.Logger = testLogger()
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.Argon2 == (user.Argon2{}) {
		opts.Argon2 = cheapArgon2
	}
	if opts.Memory.Root == nil {
		opts.Memory = fakeMemory(nil)
	}
	// A job's own timer, which runs on the wall clock, would now and then hold the job a test triggers.
	opts.ManualJobs = true
	a, err := app.New(ctx, cfg, opts)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	for _, job := range a.Scheduler().Status() {
		if job.About == "" {
			t.Errorf("the job %s says nothing About itself, which the dashboard's System page shows", job.Name)
		}
	}
	in := &instance{app: a, clock: clk, stop: cancel, done: make(chan error, 1)}
	go func() { in.done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-in.done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("Run did not return after cancel")
		}
	})
	select {
	case <-a.Started():
	case err := <-in.done:
		in.done <- err
		t.Fatalf("Run returned before listening: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("listeners not bound within 10s")
	}
	return in
}

func testLogger() *slog.Logger {
	if os.Getenv("KAZARI_TEST_LOG") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return slog.New(slog.DiscardHandler)
}

func pinnedTransport(addr string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
}

func client(addr string) *http.Client {
	return &http.Client{
		Transport:     pinnedTransport(addr),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       30 * time.Second,
	}
}

type response struct {
	status int
	header http.Header
	body   string
}

func do(t *testing.T, hc *http.Client, method, url, token, host string) response {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{status: resp.StatusCode, header: resp.Header, body: string(body)}
}

func get(t *testing.T, hc *http.Client, url string) response {
	t.Helper()
	return do(t, hc, http.MethodGet, url, "", "")
}

func wantStatus(t testing.TB, r response, want int, what string) {
	t.Helper()
	if r.status != want {
		t.Fatalf("%s: status %d, want %d; body %q", what, r.status, want, truncate(r.body))
	}
}

func truncate(s string) string {
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}

func bundle(t testing.TB, files map[string]string) *bytes.Buffer {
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

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

const (
	indexHTML = "<!doctype html><title>Demo</title><link rel=stylesheet href=style.css><h1>Hello</h1>"
	styleCSS  = "h1 { color: teal; }"
)

func TestEndToEnd(t *testing.T) {
	cfg := testConfig(t)
	in := start(t, cfg)
	addr := in.app.Addrs().HTTP
	if addr == "" || in.app.Addrs().HTTPS != "" || in.app.Addrs().Admin != "" {
		t.Fatalf("Addrs = %+v", in.app.Addrs())
	}
	hc := client(addr)
	ctx := context.Background()
	const day = 24 * time.Hour

	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: hc})
	if _, err := admin.CreateUser(ctx, user.CreateBody{Handle: "peter", Email: "peter@example.com"}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	issued, err := admin.IssueKey(ctx, "peter", user.IssueKeyBody{Label: "e2e"})
	if err != nil {
		t.Fatalf("issue key: %v", err)
	}
	key := issued.Key
	userAPI := apiclient.New("http://api.localhost", key, apiclient.Options{HTTP: hc})

	files := map[string]string{"index.html": indexHTML, "style.css": styleCSS}
	res, err := userAPI.CreateBundle(ctx, artifact.CreateManifest{Slug: "demo", Name: "Demo", Description: "e2e demo"}, bundle(t, files))
	if err != nil {
		t.Fatalf("create bundle: %v", err)
	}
	if res.URL != "http://demo.localhost/" || res.Version != 1 {
		t.Fatalf("create = %+v", res)
	}

	page := get(t, hc, "http://demo.localhost/")
	wantStatus(t, page, http.StatusOK, "GET demo /")
	if page.body != indexHTML {
		t.Errorf("index body = %q", page.body)
	}
	for k, want := range map[string]string{
		"Content-Security-Policy": config.DefaultCSP,
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "no-cache",
		"X-Robots-Tag":            "noindex",
	} {
		if got := page.header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if page.header.Get("ETag") == "" {
		t.Error("no ETag")
	}
	if ct := page.header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("index Content-Type = %q", ct)
	}
	css := get(t, hc, "http://demo.localhost/style.css")
	wantStatus(t, css, http.StatusOK, "GET style.css")
	if css.body != styleCSS || !strings.HasPrefix(css.header.Get("Content-Type"), "text/css") {
		t.Errorf("style.css = %q (%s)", css.body, css.header.Get("Content-Type"))
	}

	health := get(t, hc, "http://localhost/health")
	wantStatus(t, health, http.StatusOK, "apex /health")
	var h wire.Health
	if err := json.Unmarshal([]byte(health.body), &h); err != nil || h.Status != "ok" || h.Version != "" {
		t.Errorf("apex health = %q (%v); want status ok and no version", health.body, err)
	}
	apex := get(t, hc, "http://localhost/")
	wantStatus(t, apex, http.StatusOK, "apex /")
	if !strings.Contains(apex.body, "localhost") || !strings.HasPrefix(apex.header.Get("Content-Type"), "text/html") ||
		strings.Contains(apex.body, "version") {
		t.Errorf("apex page = %q", truncate(apex.body))
	}
	wantStatus(t, get(t, hc, "http://localhost/nope"), http.StatusNotFound, "apex /nope")

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             "http://mcp.localhost/",
		HTTPClient:           &http.Client{Transport: bearer{key, pinnedTransport(addr)}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	defer cs.Close()
	call, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "update_artifact", Arguments: map[string]any{
		"slug":  "demo",
		"files": []map[string]any{{"path": "about.html", "content": "<h1>About</h1>"}},
	}})
	if err != nil {
		t.Fatalf("update_artifact: %v", err)
	}
	if call.IsError || len(call.Content) == 0 {
		t.Fatalf("update_artifact result = %+v", call)
	}
	text, _ := call.Content[0].(*mcp.TextContent)
	if text == nil || !strings.Contains(text.Text, "version 2") {
		t.Fatalf("update_artifact text = %+v", call.Content[0])
	}

	wantStatus(t, get(t, hc, "http://demo.localhost/about.html"), http.StatusOK, "latest about.html")
	wantStatus(t, get(t, hc, "http://demo--v1.localhost/about.html"), http.StatusNotFound, "v1 about.html")
	v1 := get(t, hc, "http://demo--v1.localhost/")
	wantStatus(t, v1, http.StatusOK, "v1 /")
	// A version's page is re-fetched so turning review on reaches it; its other files are kept for good.
	if v1.body != indexHTML || v1.header.Get("Cache-Control") != "no-cache" {
		t.Errorf("v1 / = %q, Cache-Control %q, want the page and no-cache", v1.body, v1.header.Get("Cache-Control"))
	}
	if css := get(t, hc, "http://demo--v1.localhost/style.css"); !strings.Contains(css.header.Get("Cache-Control"), "immutable") {
		t.Errorf("v1 /style.css: Cache-Control %q, want immutable", css.header.Get("Cache-Control"))
	}

	detail, err := userAPI.Get(ctx, "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Versions) != 2 || detail.Artifact.LatestVersion != 2 {
		t.Fatalf("get demo: %d versions, latest %d", len(detail.Versions), detail.Artifact.LatestVersion)
	}

	stale, err := userAPI.MarkStale(ctx, "demo", "")
	if err != nil {
		t.Fatalf("mark stale: %v", err)
	}
	if want := in.clock.Now().Add(14 * day); !stale.ExpiresAt.Equal(want) {
		t.Errorf("expires_at = %v, want %v", stale.ExpiresAt, want)
	}
	wantStatus(t, get(t, hc, "http://demo.localhost/"), http.StatusOK, "stale but in grace")

	sweep := func() {
		t.Helper()
		if err := admin.RunJob(ctx, "sweep"); err != nil {
			t.Fatalf("run sweep: %v", err)
		}
	}
	in.clock.Advance(15 * day)
	sweep()
	wantStatus(t, get(t, hc, "http://demo.localhost/"), http.StatusNotFound, "soft-deleted")
	list, err := admin.AdminListArtifacts(ctx, apiclient.ListParams{Deleted: "include"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Slug != "demo" || list.Items[0].DeletedAt == nil {
		t.Fatalf("admin listing after soft delete = %+v", list.Items)
	}

	in.clock.Advance(31 * day)
	sweep()
	gone := get(t, hc, "http://demo.localhost/")
	wantStatus(t, gone, http.StatusGone, "purged")

	if _, err := userAPI.CreateBundle(ctx, artifact.CreateManifest{Slug: "demo", Name: "Demo", Description: "x"}, bundle(t, files)); err == nil {
		t.Fatal("re-creating a tombstoned slug succeeded")
	}

	in.clock.Advance(91 * day)
	sweep()
	wantStatus(t, get(t, hc, "http://demo.localhost/"), http.StatusNotFound, "tombstone removed")
	again, err := userAPI.CreateBundle(ctx, artifact.CreateManifest{Slug: "demo", Name: "Demo again", Description: "x"}, bundle(t, files))
	if err != nil {
		t.Fatalf("re-create after tombstone: %v", err)
	}
	if again.Version != 1 {
		t.Errorf("re-created version = %d, want 1", again.Version)
	}
	wantStatus(t, get(t, hc, "http://demo.localhost/"), http.StatusOK, "re-created")

	wantStatus(t, do(t, hc, http.MethodPost, "http://api.localhost/v1/artifacts", "", ""), http.StatusUnauthorized, "unauthenticated create")
	wantStatus(t, do(t, hc, http.MethodGet, "http://api.localhost/v1/artifacts", "kzk_bogus", ""), http.StatusUnauthorized, "bogus key")
	wantStatus(t, do(t, hc, http.MethodGet, "http://admin.localhost/v1/users", "", ""), http.StatusUnauthorized, "admin without token")
	wantStatus(t, do(t, hc, http.MethodGet, "http://admin.localhost/v1/users", key, ""), http.StatusForbidden, "admin with member key")

	meta := get(t, hc, "http://mcp.localhost/.well-known/oauth-protected-resource")
	wantStatus(t, meta, http.StatusOK, "protected resource metadata")
	var rm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if err := json.Unmarshal([]byte(meta.body), &rm); err != nil {
		t.Fatalf("metadata %q: %v", meta.body, err)
	}
	if rm.Resource != "http://mcp.localhost/" || len(rm.AuthorizationServers) != 1 || rm.AuthorizationServers[0] != "http://mcp.localhost" {
		t.Errorf("metadata = %+v", rm)
	}
	unauth := do(t, hc, http.MethodPost, "http://mcp.localhost/mcp", "", "")
	wantStatus(t, unauth, http.StatusUnauthorized, "mcp without token")
	if got := unauth.header.Get("WWW-Authenticate"); !strings.Contains(got, `resource_metadata="http://mcp.localhost/.well-known/oauth-protected-resource"`) {
		t.Errorf("WWW-Authenticate = %q", got)
	}

	metrics := get(t, hc, "http://admin.localhost/metrics")
	wantStatus(t, metrics, http.StatusOK, "metrics")
	for _, want := range []string{
		"http_server_request_duration_seconds_count", `kazari_surface="site"`, `kazari_surface="mcp"`,
		`http_route="/{path...}"`, `http_route="/.well-known/oauth-protected-resource"`, `kazari_job_name="sweep"`, "target_info{", "go_goroutine_count",
	} {
		if !strings.Contains(metrics.body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}

	notAPI := do(t, hc, http.MethodGet, "http://api.localhost/", key, "")
	wantStatus(t, notAPI, http.StatusNotFound, "api /")
	if !strings.HasPrefix(notAPI.header.Get("Content-Type"), "application/json") {
		t.Errorf("api / Content-Type = %q", notAPI.header.Get("Content-Type"))
	}
	if notAPI.header.Get("Referrer-Policy") != "no-referrer" || notAPI.header.Get("Cache-Control") != "no-store" {
		t.Errorf("api / lacks the control-plane headers: %v", notAPI.header)
	}

	mixed := do(t, hc, http.MethodGet, "http://api.localhost/health", "", "Admin.Localhost")
	wantStatus(t, mixed, http.StatusOK, "Admin.Localhost /health")
	wantStatus(t, do(t, hc, http.MethodGet, "http://api.localhost/v1/users", adminToken, "ADMIN.localhost."), http.StatusOK, "ADMIN.localhost. /v1/users")
	wantStatus(t, do(t, hc, http.MethodGet, "http://x/", "", "Demo.LOCALHOST"), http.StatusOK, "Demo.LOCALHOST /")
}

func TestHTTPSSelfSigned(t *testing.T) {
	cfg := testConfig(t)
	cfg.ExternalScheme = "https"
	cfg.TLS.Mode = "self-signed"
	cfg.Listen = config.Listen{HTTPS: "127.0.0.1:0", HTTP: "127.0.0.1:0", ClientIPHeader: cfg.Listen.ClientIPHeader}
	in := start(t, cfg)
	addrs := in.app.Addrs()
	if addrs.HTTPS == "" || addrs.HTTP == "" {
		t.Fatalf("Addrs = %+v", addrs)
	}

	tr := pinnedTransport(addrs.HTTPS)
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, ServerName: "demo.localhost"}
	hc := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	resp, err := hc.Get("https://demo.localhost/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "Not found") {
		t.Errorf("unknown slug over https: %d %q", resp.StatusCode, truncate(string(body)))
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		t.Fatal("no peer certificate")
	}
	if err := resp.TLS.PeerCertificates[0].VerifyHostname("demo.localhost"); err != nil {
		t.Errorf("certificate does not cover demo.localhost: %v", err)
	}

	health := do(t, hc, http.MethodGet, "https://localhost/health", "", "")
	wantStatus(t, health, http.StatusOK, "apex health over https")

	plain := client(addrs.HTTP)
	r := do(t, plain, http.MethodGet, "http://127.0.0.1/x?y=1", "", "demo.localhost")
	wantStatus(t, r, http.StatusMovedPermanently, "http redirect")
	if loc := r.header.Get("Location"); loc != "https://demo.localhost/x?y=1" {
		t.Errorf("Location = %q", loc)
	}
	r = do(t, plain, http.MethodGet, "http://127.0.0.1/x", "", "demo.localhost:8080")
	if loc := r.header.Get("Location"); loc != "https://demo.localhost/x" {
		t.Errorf("Location with port = %q", loc)
	}
	wantStatus(t, do(t, plain, http.MethodGet, "http://127.0.0.1/x", "", "evil.example"), http.StatusNotFound, "redirect for a foreign host")
	wantStatus(t, do(t, plain, http.MethodGet, "http://127.0.0.1/health", "", "demo.localhost"), http.StatusOK, "plain /health")
}

func TestAdminListener(t *testing.T) {
	cfg := testConfig(t)
	cfg.Admin.Listen = "127.0.0.1:0"
	in := start(t, cfg)
	addr := in.app.Addrs().Admin
	if addr == "" {
		t.Fatalf("Addrs = %+v", in.app.Addrs())
	}
	hc := client(addr)
	wantStatus(t, do(t, hc, http.MethodGet, "http://"+addr+"/health", "", ""), http.StatusOK, "admin listener /health")
	wantStatus(t, do(t, hc, http.MethodGet, "http://"+addr+"/v1/users", "", ""), http.StatusUnauthorized, "admin listener without token")
	wantStatus(t, do(t, hc, http.MethodGet, "http://"+addr+"/v1/users", adminToken, "anything.example"), http.StatusOK, "admin listener with token")
	jobs := do(t, hc, http.MethodGet, "http://"+addr+"/v1/jobs", adminToken, "")
	wantStatus(t, jobs, http.StatusOK, "jobs")
	for _, name := range []string{"sweep", "gc", "uploads-expire", "oauth-cleanup", "views-flush", "views-prune", "audit-prune"} {
		if !strings.Contains(jobs.body, `"`+name+`"`) {
			t.Errorf("jobs lack %s: %s", name, jobs.body)
		}
	}
	for _, name := range []string{"gc", "uploads-expire", "oauth-cleanup", "views-flush", "views-prune", "audit-prune"} {
		if err := in.app.Scheduler().Trigger(context.Background(), name); err != nil {
			t.Errorf("trigger %s: %v", name, err)
		}
	}

	pub := client(in.app.Addrs().HTTP)
	wantStatus(t, get(t, pub, "http://admin.localhost/metrics"), http.StatusNotFound, "public admin /metrics")
	wantStatus(t, do(t, pub, http.MethodGet, "http://admin.localhost/v1/users", adminToken, ""), http.StatusNotFound, "public admin /v1/users")
}

// A blob no row records, as a crash mid-publish leaves, goes at the gc sweep once a day old.
func TestGCSweepsOrphanBlobs(t *testing.T) {
	cfg := testConfig(t)
	in := start(t, cfg)
	write := func(content string, age time.Duration) string {
		t.Helper()
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		p := filepath.Join(cfg.BlobDir(), hash[:2], hash)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		mtime := in.clock.Now().Add(-age)
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := write("left by a crash", 48*time.Hour)
	recent := write("being published", time.Minute)

	if err := in.app.Scheduler().Trigger(context.Background(), "gc"); err != nil {
		t.Fatalf("trigger gc: %v", err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old file no row records after gc: Stat err = %v, want it removed", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("recent file after gc: %v, want it kept", err)
	}
}

func TestGCKeepsBlobsAfterMigrating(t *testing.T) {
	cfg := testConfig(t)
	emptyDB.Copy(t, cfg.DBPath())
	content := "a page deleted since the migration had it"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	d, err := db.Open(t.Context(), cfg.DBPath(), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.ExecContext(t.Context(), `INSERT INTO blob (hash, size, created_at) VALUES (?, ?, ?)`,
		hash, len(content), db.Nanos(testStart.Add(-48*time.Hour)))
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(cfg.BlobDir(), hash[:2], hash)
	copied := filepath.Join(cfg.DataDir, db.CopiesDir, "kazari-0001.db")
	for _, p := range []string{blob, copied} {
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := testStart.Add(-time.Hour)
	if err := os.Chtimes(copied, at, at); err != nil {
		t.Fatal(err)
	}
	in := start(t, cfg)

	if err := in.app.Scheduler().Trigger(t.Context(), "gc"); err != nil {
		t.Fatalf("trigger gc: %v", err)
	}
	if _, err := os.Stat(blob); err != nil {
		t.Errorf("unreferenced blob after gc an hour after the migration: %v, want it kept", err)
	}
	in.clock.Advance(24 * time.Hour)
	if err := in.app.Scheduler().Trigger(t.Context(), "gc"); err != nil {
		t.Fatalf("trigger gc: %v", err)
	}
	if _, err := os.Stat(blob); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unreferenced blob after gc a day after the migration: Stat err = %v, want it removed", err)
	}
}

func TestNewRefusesNewerSchema(t *testing.T) {
	cfg := testConfig(t)
	emptyDB.Copy(t, cfg.DBPath())
	d, err := db.Open(t.Context(), cfg.DBPath(), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var known int
	err = d.QueryRowContext(t.Context(), `SELECT max(version) FROM schema_migration`).Scan(&known)
	if err == nil {
		_, err = d.ExecContext(t.Context(), `INSERT INTO schema_migration (version, name, applied_at) VALUES (?, 'newer.sql', 1)`, known+1)
	}
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(cfg.DataDir, db.CopiesDir, fmt.Sprintf("kazari-%04d.db", known))
	if err := os.MkdirAll(filepath.Dir(copied), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		age  time.Duration
		want string
	}{
		{"recent copy", time.Hour, "kazari admin restore-backup " + copied + " --force"},
		{"copy past the gc hold", 48 * time.Hour, "restore a backup taken before the upgrade; the copy taken before it migrated, " + copied + ", is from 2025-12-30 12:00 UTC"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			at := testStart.Add(-tt.age)
			if err := os.Chtimes(copied, at, at); err != nil {
				t.Fatal(err)
			}
			a, err := app.New(t.Context(), cfg, app.Options{Now: func() time.Time { return testStart }, Logger: testLogger()})
			if err == nil {
				a.Close()
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("New on a database a newer release migrated = %v, want it to say %q", err, tt.want)
			}
		})
	}
}

func TestWriteBudgetShared(t *testing.T) {
	cfg := testConfig(t)
	cfg.Limits.WriteRatePerMinute = 2
	in := start(t, cfg)
	hc := client(in.app.Addrs().HTTP)
	ctx := context.Background()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: hc})
	if _, err := admin.CreateUser(ctx, user.CreateBody{Handle: "peter"}); err != nil {
		t.Fatal(err)
	}
	issued, err := admin.IssueKey(ctx, "peter", user.IssueKeyBody{Label: "rate"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		wantStatus(t, do(t, hc, http.MethodPost, "http://api.localhost/v1/uploads", issued.Key, ""), http.StatusCreated,
			fmt.Sprintf("REST write %d", i+1))
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             "http://mcp.localhost/",
		HTTPClient:           &http.Client{Transport: bearer{issued.Key, pinnedTransport(in.app.Addrs().HTTP)}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "begin_upload", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := res.Content[0].(*mcp.TextContent); !res.IsError || text == nil || !strings.HasPrefix(text.Text, "rate_limited: ") {
		t.Errorf("MCP write over the shared budget = %+v", res.Content)
	}
}

func TestGracefulShutdown(t *testing.T) {
	cfg := testConfig(t)
	clk := &clock{t: time.Now()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, err := app.New(ctx, cfg, app.Options{Now: clk.Now, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	select {
	case <-a.Started():
	case err := <-done:
		t.Fatalf("Run: %v", err)
	}
	addr := a.Addrs().HTTP
	wantStatus(t, get(t, client(addr), "http://localhost/health"), http.StatusOK, "health before shutdown")
	scheduled := func() bool {
		return slices.ContainsFunc(a.Scheduler().Status(), func(j scheduler.JobStatus) bool { return j.NextRun != nil })
	}
	for deadline := time.Now().Add(5 * time.Second); !scheduled(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Error("no job has a next run 5s after the start: the scheduler's timers are not running")
			break
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5s")
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Error("port still accepting connections after shutdown")
	}
	if err := a.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestListenError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg := testConfig(t)
	cfg.Listen.HTTP = ln.Addr().String()
	a, err := app.New(context.Background(), cfg, app.Options{Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(context.Background()) }()
	select {
	case err := <-done:
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("Run = %v, want EADDRINUSE", err)
		}
	case <-a.Started():
		t.Fatal("Started closed although the port is taken")
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not fail")
	}
}

func TestCloseStopsACMEWithoutRun(t *testing.T) {
	cfg := testConfig(t)
	cfg.ExternalScheme = "https"
	cfg.Listen = config.Listen{HTTPS: "127.0.0.1:0", HTTP: "127.0.0.1:0", ClientIPHeader: cfg.Listen.ClientIPHeader}
	cfg.TLS.Mode = "acme"
	cfg.TLS.DNSProvider = "cloudflare"
	cfg.TLS.DNS.APIToken = "token"
	a, err := app.New(t.Context(), cfg, app.Options{Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	var stacks strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&stacks, 1); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stacks.String(), "certmagic.(*Cache).maintainAssets") {
		t.Error("the certificate cache's maintenance goroutine runs on after Close")
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	cfg := testConfig(t)
	cfg.BaseDomain = "Bad Domain"
	if _, err := app.New(context.Background(), cfg, app.Options{}); err == nil || !strings.Contains(err.Error(), "base_domain") {
		t.Errorf("New = %v, want a base_domain error", err)
	}
	cfg = testConfig(t)
	cfg.Listen.ProxyMode = false
	cfg.Listen.HTTPS = "127.0.0.1:0"
	cfg.TLS.Mode = "files"
	cfg.TLS.CertFile = filepath.Join(t.TempDir(), "missing.pem")
	cfg.TLS.KeyFile = cfg.TLS.CertFile
	_, err := app.New(context.Background(), cfg, app.Options{})
	if err == nil {
		t.Fatal("New with missing certificate files succeeded")
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func selfConfig(t *testing.T, dnsAddr string) config.Config {
	t.Helper()
	cfg := testConfig(t)
	// Under localhost the readiness check at start asks no nameserver.
	cfg.BaseDomain = "art.kazari.localhost"
	cfg.ExternalScheme = "https"
	cfg.Listen = config.Listen{HTTPS: "127.0.0.1:0", HTTP: "127.0.0.1:0", ClientIPHeader: cfg.Listen.ClientIPHeader, DNS: dnsAddr}
	cfg.TLS.Mode = "acme"
	// Unreachable, so no order leaves this host.
	cfg.TLS.CA = "https://127.0.0.1:1/directory"
	cfg.TLS.DNSProvider = certs.SelfProvider
	cfg.TLS.DNS.APIToken = ""
	return cfg
}

func TestSelfResponder(t *testing.T) {
	cfg := selfConfig(t, "127.0.0.1:0")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a, err := app.New(ctx, cfg, app.Options{Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	select {
	case <-a.Started():
	case err := <-done:
		t.Fatalf("Run: %v", err)
	}
	addrs := a.Addrs().DNS
	if len(addrs) != 1 {
		t.Fatalf("Addrs().DNS = %v, want one address", addrs)
	}
	if err := certs.Echo(t.Context(), addrs[0], cfg.BaseDomain); err != nil {
		t.Errorf("Echo(%s) = %v, want the responder's answer", addrs[0], err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
}

func TestSelfResponderPortTaken(t *testing.T) {
	held, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ln, err := net.Listen("tcp", held.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a, err := app.New(t.Context(), selfConfig(t, ln.Addr().String()), app.Options{Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(t.Context()) }()
	select {
	case err := <-done:
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("Run = %v, want EADDRINUSE", err)
		}
	case <-a.Started():
		t.Fatal("Started closed although listen.dns is taken")
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not fail")
	}
}

// With backup.dir the backup job writes a dated backup there, whenever it is triggered.
func TestBackupJob(t *testing.T) {
	cfg := testConfig(t)
	in := start(t, cfg)
	if err := in.app.Scheduler().Trigger(t.Context(), "backup"); !errors.Is(err, scheduler.ErrUnknownJob) {
		t.Errorf("Trigger(backup) without backup.dir = %v, want ErrUnknownJob", err)
	}

	cfg = testConfig(t)
	cfg.Backup.Dir = filepath.Join(t.TempDir(), "backups")
	in = start(t, cfg)
	if err := in.app.Scheduler().Trigger(t.Context(), "backup"); err != nil {
		t.Fatalf("Trigger(backup): %v", err)
	}
	entries, err := os.ReadDir(cfg.Backup.Dir)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "kazari-") {
		t.Fatalf("backup.dir after the job = %v, %v; want one dated backup", entries, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Backup.Dir, entries[0].Name(), "kazari.db")); err != nil {
		t.Errorf("the dated backup has no database: %v", err)
	}
}
