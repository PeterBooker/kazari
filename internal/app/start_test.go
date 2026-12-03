package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/dirlock"
	"github.com/PeterBooker/kazari/internal/sqlite"
	"github.com/PeterBooker/kazari/internal/user"
)

func TestDataDirHeldByOneServer(t *testing.T) {
	cfg := testConfig(t)
	in := start(t, cfg)
	socket := in.app.Addrs().Socket

	second := cfg
	second.Admin.Socket = filepath.Join(t.TempDir(), "other.sock")
	_, err := app.New(t.Context(), second, app.Options{Logger: testLogger()})
	var locked *dirlock.LockedError
	if !errors.As(err, &locked) || locked.PID != os.Getpid() {
		t.Fatalf("second app.New on the same data_dir = %v, want a LockedError naming pid %d", err, os.Getpid())
	}
	if !strings.Contains(err.Error(), "another kazari (pid ") || !strings.Contains(err.Error(), cfg.DataDir) {
		t.Errorf("second app.New error = %q, want it to name the holder and the directory", err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Errorf("the first server's admin socket after the second failed: %v", err)
	}
}

func TestAdminSocketOfAnotherServer(t *testing.T) {
	cfg := testConfig(t)
	in := start(t, cfg)
	socket := in.app.Addrs().Socket

	// Another data directory, the same absolute socket.
	second := testConfig(t)
	second.Admin.Socket = socket
	a, err := app.New(t.Context(), second, app.Options{Logger: testLogger(), Now: in.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	err = a.Run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "another server answers on the admin socket") {
		t.Errorf("Run with a live socket at admin.socket = %v, want a refusal", err)
	}
	if fi, err := os.Stat(socket); err != nil || fi.Mode().Type() != os.ModeSocket {
		t.Fatalf("the first server's socket after the second gave up: %v", err)
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatalf("dial the first server's socket: %v", err)
	}
	// Left open, the connection holds up the first server's shutdown.
	conn.Close()
}

func TestHealthByAddressInProxyMode(t *testing.T) {
	in := start(t, testConfig(t))
	hc := client(in.app.Addrs().HTTP)
	for _, host := range []string{"10.0.0.5:8080", "127.0.0.1", "backend.internal"} {
		r := do(t, hc, http.MethodGet, "http://"+host+"/health", "", host)
		if r.status != http.StatusOK || !strings.Contains(r.body, `"status":"ok"`) {
			t.Errorf("GET /health with Host %s = %d %q, want the liveness answer", host, r.status, truncate(r.body))
		}
	}
	// An artifact host's /health is the artifact's own path.
	r := do(t, hc, http.MethodGet, "http://demo.localhost/health", "", "demo.localhost")
	if r.status != http.StatusNotFound {
		t.Errorf("GET demo.localhost/health = %d, want the site's 404 for an unknown artifact", r.status)
	}
}

func TestSettingSources(t *testing.T) {
	cfg := testConfig(t)
	origin := config.Origin{File: "/etc/kazari/kazari.yaml", Keys: map[string]config.Source{
		"base_domain": {Line: 1},
		"data_dir":    {Env: "KAZARI_DATA_DIR", EnvFile: "/etc/kazari/kazari.env"},
	}}
	in := startWith(t, cfg, app.Options{Origin: origin})
	r := do(t, client(in.app.Addrs().HTTP), http.MethodGet, "http://admin.localhost/v1/settings/sources", adminToken, "")
	wantStatus(t, r, http.StatusOK, "GET /v1/settings/sources")
	var got map[string]string
	if err := json.Unmarshal([]byte(r.body), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"base_domain": "line 1 of /etc/kazari/kazari.yaml",
		"data_dir":    "KAZARI_DATA_DIR in /etc/kazari/kazari.env",
	}
	if len(got) != len(want) || got["base_domain"] != want["base_domain"] || got["data_dir"] != want["data_dir"] {
		t.Errorf("sources = %v, want %v", got, want)
	}
}

// lateProvider is an OpenID Connect provider that answers discovery only
// once it is up. It then renews the refresh token "ana-refresh", or refuses
// it once refuse is called.
type lateProvider struct {
	srv     *httptest.Server
	mu      sync.Mutex
	up      bool
	refuses bool
}

func newLateProvider(t *testing.T) *lateProvider {
	t.Helper()
	p := &lateProvider{}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		up, refuses := p.up, p.refuses
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if up && r.URL.Path == "/token" && r.PostFormValue("grant_type") == "refresh_token" {
			if r.PostFormValue("refresh_token") != "ana-refresh" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request", "error_description": "not a refresh token of this provider"})
				return
			}
			if refuses {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "AADSTS50057: The user account is disabled."})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": "upstream", "token_type": "Bearer", "expires_in": 3600})
			return
		}
		if !up || r.URL.Path != "/.well-known/openid-configuration" {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 p.srv.URL,
			"authorization_endpoint": p.srv.URL + "/authorize",
			"token_endpoint":         p.srv.URL + "/token",
			"jwks_uri":               p.srv.URL + "/jwks",
		})
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *lateProvider) start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.up = true
}

func (p *lateProvider) refuse() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuses = true
}

func TestIdentityProviderComesUpLate(t *testing.T) {
	idp := newLateProvider(t)
	cfg := testConfig(t)
	cfg.Auth.OIDC = &config.OIDC{Issuer: idp.srv.URL, ClientID: "kazari", ClientSecret: "secret", AutoProvision: true}
	in := startWith(t, cfg, app.Options{OIDCClient: idp.srv.Client()})
	hc := client(in.app.Addrs().HTTP)

	// The pages serve while the provider is down.
	wantStatus(t, get(t, hc, "http://localhost/health"), http.StatusOK, "the apex's /health with the provider down")

	signIn := func() response {
		t.Helper()
		b := newBrowser(t, in.app.Addrs().HTTP)
		return b.get(b.follow(b.get("http://admin.localhost/"), "the dashboard without a session"))
	}
	r := signIn()
	if r.status != http.StatusServiceUnavailable || !strings.Contains(r.body, "Sign-in is temporarily unavailable") {
		t.Fatalf("sign-in with the provider down = %d %q, want 503 saying so", r.status, truncate(r.body))
	}

	idp.start()
	if err := in.app.Scheduler().Trigger(context.Background(), "oidc-discovery"); err != nil {
		t.Fatalf("oidc-discovery with the provider up: %v", err)
	}
	r = signIn()
	if r.status != http.StatusFound || !strings.HasPrefix(r.header.Get("Location"), idp.srv.URL+"/authorize?") {
		t.Errorf("sign-in with the provider up = %d to %q, want the provider's authorize endpoint", r.status, r.header.Get("Location"))
	}
}

// The identity check from the configuration to a request: sign-in asks for
// a refresh token, the oidc-check job redeems the ones stored, and the key
// of a person the provider refuses stops working. A provider that cannot be
// asked cuts nobody off.
func TestIdentityCheck(t *testing.T) {
	ctx := t.Context()
	idp := newLateProvider(t)
	cfg := testConfig(t)
	cfg.Auth.OIDC = &config.OIDC{Issuer: idp.srv.URL, ClientID: "kazari", ClientSecret: "secret", AutoProvision: true,
		CheckInterval: config.Duration(24 * time.Hour), TokenKey: "the-token-key-of-this-instance!!!"}

	// Ana signed in at the provider on an earlier run, and her refresh
	// token is in the database, sealed.
	emptyDB.Copy(t, cfg.DBPath())
	db, err := sqlite.Open(ctx, cfg.DBPath(), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	seeded := time.Date(2025, 12, 30, 12, 0, 0, 0, time.UTC)
	users := sqlite.NewUserStore(db)
	err = errors.Join(
		users.CreateUser(ctx, &user.User{Handle: "ana", Role: user.RoleMember, CreatedAt: seeded}),
		users.LinkIdentity(ctx, "ana", user.Identity{Issuer: idp.srv.URL, Subject: "ana-at-the-provider", LastLoginAt: seeded,
			RefreshToken: user.NewTokenSealer(cfg.Auth.OIDC.TokenKey, idp.srv.URL, "kazari").Seal("ana-refresh")}),
		db.Close(),
	)
	if err != nil {
		t.Fatal(err)
	}

	in := startWith(t, cfg, app.Options{OIDCClient: idp.srv.Client()})
	hc := client(in.app.Addrs().HTTP)
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: hc})
	issued, err := admin.IssueKey(ctx, "ana", api.IssueKeyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	withKey := func() int {
		t.Helper()
		return do(t, hc, http.MethodGet, "http://api.localhost/v1/me", issued.Key, "").status
	}
	check := func() error { return in.app.Scheduler().Trigger(ctx, "oidc-check") }

	if err := check(); err == nil {
		t.Error("oidc-check with the provider down succeeded, want its error")
	}
	if got := withKey(); got != http.StatusOK {
		t.Errorf("Ana's key with the provider down: status %d, want 200", got)
	}

	idp.start()
	if err := in.app.Scheduler().Trigger(ctx, "oidc-discovery"); err != nil {
		t.Fatalf("oidc-discovery with the provider up: %v", err)
	}
	b := newBrowser(t, in.app.Addrs().HTTP)
	r := b.get(b.follow(b.get("http://admin.localhost/"), "the dashboard without a session"))
	if loc, err := url.Parse(r.header.Get("Location")); err != nil || !strings.Contains(loc.Query().Get("scope"), "offline_access") {
		t.Errorf("sign-in with auth.oidc.check_interval goes to %q, want the offline_access scope asked for", r.header.Get("Location"))
	}
	if err := check(); err != nil {
		t.Errorf("oidc-check with the provider renewing: %v", err)
	}
	if got := withKey(); got != http.StatusOK {
		t.Errorf("Ana's key after the provider renewed her sign-in: status %d, want 200", got)
	}

	// Renewed a moment ago, Ana is not due again until the interval has
	// passed.
	idp.refuse()
	if err := check(); err != nil {
		t.Errorf("oidc-check with nobody due: %v", err)
	}
	if got := withKey(); got != http.StatusOK {
		t.Errorf("Ana's key before she is due again: status %d, want 200", got)
	}
	in.clock.Advance(24 * time.Hour)
	if err := check(); err != nil {
		t.Errorf("oidc-check with the provider refusing: %v, want no error: a refusal is an answer", err)
	}
	if got := withKey(); got != http.StatusUnauthorized {
		t.Errorf("Ana's key after the provider refused her: status %d, want 401", got)
	}
	if u, err := admin.GetUser(ctx, "ana"); err != nil || u.IdentityRefusedAt == nil {
		t.Errorf("GET /users/ana = %+v, %v; want identity_refused_at", u, err)
	}
}
