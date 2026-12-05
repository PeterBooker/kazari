package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
	"github.com/PeterBooker/kazari/internal/wire"
)

func TestMain(m *testing.M) {
	time.Local = time.FixedZone("CEST", 2*60*60)
	os.Exit(m.Run())
}

func envMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

type result struct {
	code           int
	stdout, stderr string
}

func runCLI(t *testing.T, env map[string]string, args ...string) result {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["HOME"]; !ok {
		env["HOME"] = t.TempDir()
	}
	return runCLIWith(t, env, strings.NewReader(""), nil, args...)
}

// Retries record their waits instead of sleeping.
func runCLIWith(t *testing.T, env map[string]string, stdin io.Reader, terminal func() bool, args ...string) result {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["HOME"]; !ok {
		env["HOME"] = t.TempDir()
	}
	e := cli.Env{Stdin: stdin, LookupEnv: envMap(env)}
	if terminal != nil {
		e.IsTerminal = func(stream any) bool { return stream == stdin && terminal() }
	}
	return runEnv(t, e, args...)
}

// The clock reads t0 and a retry records no wait.
func runEnv(t *testing.T, e cli.Env, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	e.Stdout, e.Stderr = &stdout, &stderr
	if e.Now == nil {
		e.Now = func() time.Time { return t0 }
	}
	if e.Sleep == nil {
		e.Sleep = func(context.Context, time.Duration) error { return nil }
	}
	code := cli.Run(t.Context(), args, e)
	return result{code, stdout.String(), stderr.String()}
}

type fakeAPI struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	seen   []string
	auth   []string
}

func newFakeAPI(t *testing.T, routes map[string]http.HandlerFunc) (*fakeAPI, *httptest.Server) {
	t.Helper()
	f := &fakeAPI{t: t, routes: routes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.seen = append(f.seen, key)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	h, ok := f.routes[key]
	f.mu.Unlock()
	if !ok {
		f.t.Errorf("unexpected request %s", key)
		reply(w, http.StatusNotFound, wire.ErrorResponse{Error: wire.Error{Code: "not_found", Message: "no route"}})
		return
	}
	h(w, r)
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func replyWith(status int, v any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { reply(w, status, v) }
}

var demo = artifact.View{
	Slug: "demo", Name: "Demo page", Owner: "peter", Visibility: "public",
	Metadata: map[string]string{"team": "web"}, URL: "https://demo.art.test",
	PublishedVersion: 2, LatestVersion: 3, SizeBytes: 1536, CreatedAt: t0, UpdatedAt: t0.Add(time.Hour),
}

// Answers without a network: an empty list for /v1/users, an empty object otherwise,
// and keeps each address and key.
type recorder struct {
	mu   sync.Mutex
	seen []string
}

func (rec *recorder) RoundTrip(r *http.Request) (*http.Response, error) {
	rec.mu.Lock()
	rec.seen = append(rec.seen, r.URL.Scheme+"://"+r.URL.Host+r.URL.Path+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	rec.mu.Unlock()
	body := "{}"
	if r.URL.Path == "/v1/users" {
		body = "[]"
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

type endpoints struct {
	URL, Token, AdminURL, AdminToken string
}

func observe(t *testing.T, env map[string]string, flags []string) (endpoints, []string) {
	t.Helper()
	t.Chdir(t.TempDir())
	var got endpoints
	var errs []string
	for _, cmd := range [][]string{{"me"}, {"admin", "users", "list"}} {
		rec := &recorder{}
		r := runEnv(t, cli.Env{LookupEnv: envMap(env), Transport: rec}, append(slices.Clone(flags), cmd...)...)
		if r.code != 0 {
			errs = append(errs, r.stderr)
		}
		for _, s := range rec.seen {
			where, key, _ := strings.Cut(s, " ")
			if base, ok := strings.CutSuffix(where, "/v1/me"); ok {
				got.URL, got.Token = base, key
			}
			if base, ok := strings.CutSuffix(where, "/v1/users"); ok {
				got.AdminURL, got.AdminToken = base, key
			}
		}
	}
	return got, errs
}

func TestSettingsPrecedence(t *testing.T) {
	writeConfig := func(t *testing.T, dir, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "kazari"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "kazari", "config.yaml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const file = `url: https://api.file.test
token: file-token
admin_url: https://admin.file.test
admin_token: file-admin
`
	tests := []struct {
		name    string
		config  string
		env     map[string]string
		flags   []string
		want    endpoints
		wantErr string
	}{
		{
			name:   "file only",
			config: file,
			want:   endpoints{URL: "https://api.file.test", Token: "file-token", AdminURL: "https://admin.file.test", AdminToken: "file-admin"},
		},
		{
			name:   "env beats file",
			config: file,
			env:    map[string]string{"KAZARI_URL": "https://api.env.test", "KAZARI_TOKEN": "env-token", "KAZARI_ADMIN_TOKEN": "env-admin"},
			want:   endpoints{URL: "https://api.env.test", Token: "env-token", AdminURL: "https://admin.file.test", AdminToken: "env-admin"},
		},
		{
			name:   "flag beats env",
			config: file,
			env:    map[string]string{"KAZARI_URL": "https://api.env.test", "KAZARI_TOKEN": "env-token"},
			flags:  []string{"--url", "https://api.flag.test", "--admin-url", "https://admin.flag.test"},
			want:   endpoints{URL: "https://api.flag.test", Token: "env-token", AdminURL: "https://admin.flag.test", AdminToken: "file-admin"},
		},
		{
			name:  "admin defaults from user settings",
			flags: []string{"--url", "https://api.art.test:8443", "--token", "t"},
			want:  endpoints{URL: "https://api.art.test:8443", Token: "t", AdminURL: "https://admin.art.test:8443", AdminToken: "t"},
		},
		{
			name:    "no admin url for a non-api host",
			flags:   []string{"--url", "http://localhost:8080", "--token", "t"},
			want:    endpoints{URL: "http://localhost:8080", Token: "t"},
			wantErr: "no admin API",
		},
		{
			name:    "explicit config must exist",
			flags:   []string{"--client-config", "/nonexistent/kazari.yaml"},
			wantErr: "config /nonexistent/kazari.yaml",
		},
		{
			name:    "unknown key",
			config:  "url: x\ntokn: y\n",
			wantErr: `unknown key "tokn" in `,
		},
		{
			name:    "bad yaml",
			config:  "url: [unclosed\n",
			wantErr: "config ",
		},
		{
			name:    "wrong type",
			config:  "url: [a, b]\n",
			wantErr: "cannot unmarshal",
		},
		{
			name:    "comments only",
			config:  "# url: https://api.file.test\n",
			wantErr: "no API URL",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			xdg := t.TempDir()
			if tt.config != "" {
				writeConfig(t, xdg, tt.config)
			}
			env := map[string]string{"XDG_CONFIG_HOME": xdg}
			maps.Copy(env, tt.env)
			got, errs := observe(t, env, tt.flags)
			if tt.wantErr != "" && !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, tt.wantErr) }) {
				t.Errorf("errors %q, want one with %q", errs, tt.wantErr)
			}
			if tt.wantErr == "" && len(errs) > 0 {
				t.Errorf("errors %q, want none", errs)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("endpoints (-want +got):\n%s", diff)
			}
		})
	}
}

func TestConfigFromHome(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "kazari")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("url: https://api.art.test\ntoken: home-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := observe(t, map[string]string{"HOME": home}, nil)
	if got.Token != "home-token" {
		t.Errorf("me sent key %q, want home-token from %s", got.Token, dir)
	}
}

func TestConfigFromAppData(t *testing.T) {
	appData := t.TempDir()
	dir := filepath.Join(appData, "kazari")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("url: https://api.art.test\ntoken: appdata-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := observe(t, map[string]string{"APPDATA": appData}, nil)
	if got.Token != "appdata-token" {
		t.Errorf("me sent key %q, want appdata-token from %s", got.Token, appData)
	}
	got, _ = observe(t, map[string]string{"APPDATA": appData, "HOME": t.TempDir()}, nil)
	if got.Token == "appdata-token" {
		t.Error("me sent the key from APPDATA, want HOME's config file to come first")
	}
}

func TestRunTokenPrecedence(t *testing.T) {
	f, srv := newFakeAPI(t, map[string]http.HandlerFunc{"GET /v1/me": replyWith(200, user.Me{Handle: "peter"})})
	env := map[string]string{"KAZARI_URL": srv.URL, "KAZARI_TOKEN": "env-token"}
	if r := runCLI(t, env, "me"); r.code != 0 {
		t.Fatalf("me: %+v", r)
	}
	if r := runCLI(t, env, "--token", "flag-token", "me"); r.code != 0 {
		t.Fatalf("me: %+v", r)
	}
	if diff := cmp.Diff([]string{"Bearer env-token", "Bearer flag-token"}, f.auth); diff != "" {
		t.Errorf("Authorization (-want +got):\n%s", diff)
	}
}

func TestRunUsageErrors(t *testing.T) {
	dir := writeTree(t, map[string]string{"index.html": "x"})
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStderr string
	}{
		{"no command", nil, 2, "Usage: kazari <command>"},
		{"unknown command", []string{"frobnicate"}, 2, "kazari: unexpected argument frobnicate"},
		{"unknown flag", []string{"get", "--bogus", "demo"}, 2, "kazari: unknown flag --bogus"},
		{"missing positional", []string{"get"}, 2, `kazari: expected "<slug>"`},
		{"too many positionals", []string{"rm", "a", "b"}, 2, "kazari: unexpected argument b"},
		{"publish missing directory", []string{"publish", dir + "/nope", "--slug", "x"}, 2, "kazari: no such directory: " + dir + "/nope"},
		{"publish name that is no slug", []string{"publish", writeTree(t, map[string]string{"_/index.html": "x"}) + "/_"}, 2, `kazari: publish: "_" does not make a slug; give --slug`},
		{"publish base without update", []string{"publish", dir, "--slug", "x", "--base", "2"}, 2, "--base needs --update"},
		{"rm hard without a terminal", []string{"rm", "demo", "--hard"}, 2, "add --yes"},
		{"publish bad visibility", []string{"publish", dir, "--slug", "x", "--visibility", "secret"}, 2, `--visibility must be one of "public","unlisted","members","" but got "secret"`},
		{"bad meta", []string{"publish", dir, "--slug", "x", "--meta", "novalue"}, 2, `expected "<key>=<value>"`},
		{"visibility value", []string{"visibility", "demo", "hidden"}, 2, `<visibility> must be one of "public","unlisted","members","unpublished" but got "hidden"`},
		{"rollback version", []string{"rollback", "demo", "two"}, 2, "version must be a positive integer"},
		{"stale grace", []string{"stale", "demo", "--grace", "soon"}, 2, "stale: --grace"},
		{"update nothing", []string{"update", "demo"}, 2,
			"update: nothing to update: give a directory, --delete, --name, --description, --meta, --review or --no-review"},
		{"files without a command", []string{"files"}, 2, "Usage: kazari files <command>"},
		{"admin unknown", []string{"admin", "nuke"}, 2, "kazari: unexpected argument nuke"},
		{"admin users missing action", []string{"admin", "users"}, 2, `expected one of "list", "show", "create"`},
		{"admin enable and disable", []string{"admin", "users", "update", "ann", "--enable", "--disable"}, 2, "are exclusive"},
		{"admin update nothing", []string{"admin", "users", "update", "ann"}, 2, "nothing to change"},
		{"admin bad quota", []string{"admin", "users", "create", "ann", "--quota", "lots"}, 2, `invalid size "lots"`},
		{"admin audit since", []string{"admin", "audit", "--since", "yesterday"}, 2, "--since"},
		{"admin audit until", []string{"admin", "audit", "--until", "tomorrow"}, 2, "--until"},
		{"admin identities link without a subject", []string{"admin", "identities", "link", "ann", "--issuer", "https://idp.test"}, 2, "--subject"},
		{"admin users transfer without an owner", []string{"admin", "users", "transfer", "ann"}, 2, `expected "<owner>"`},
		{"restore without slug", []string{"restore"}, 2, `kazari: expected "<slug>"`},
		{"missing url", []string{"me"}, 2, "kazari: no API URL: run kazari login --url https://api.<base>, or set --url, KAZARI_URL or url in"},
		{"bad url", []string{"--url", "ftp://x", "--token", "t", "me"}, 2, `API URL "ftp://x" is not an http or https URL`},
		{"plain http off this machine", []string{"--url", "http://api.example.com", "--token", "t", "me"}, 2,
			"not sending the key to http://api.example.com over plain http: use https, or pass --allow-http (KAZARI_ALLOW_HTTP=1)"},
		{"missing token", []string{"--url", "http://x", "me"}, 2, "kazari: no API token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runCLI(t, nil, tt.args...)
			if r.code != tt.wantCode {
				t.Errorf("exit = %d, want %d (stderr %q)", r.code, tt.wantCode, r.stderr)
			}
			if !strings.Contains(r.stderr, tt.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", r.stderr, tt.wantStderr)
			}
			if r.stdout != "" {
				t.Errorf("stdout = %q, want empty", r.stdout)
			}
		})
	}
}

func TestRunHelp(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantStdout string
	}{
		{"help", []string{"help"}, "Commands:"},
		{"global -h", []string{"-h"}, "--admin-socket=PATH"},
		{"command --help", []string{"publish", "--help"}, "--slug=SLUG"},
		{"help admin", []string{"help", "admin"}, "admin keys"},
		{"help admin keys", []string{"help", "admin", "keys"}, "admin keys issue"},
		{"subcommand -h", []string{"admin", "keys", "issue", "-h"}, "<handle>"},
		{"check --local", []string{"check", "-h"}, "Check the --local preset of kazari serve"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runCLI(t, nil, tt.args...)
			if r.code != 0 || !strings.Contains(r.stdout, tt.wantStdout) || r.stderr != "" {
				t.Errorf("%v: exit %d, stdout %q, stderr %q; want 0, stdout containing %q", tt.args, r.code, r.stdout, r.stderr, tt.wantStdout)
			}
		})
	}
}

func TestServerHelpLeavesOutClientFlags(t *testing.T) {
	for _, cmd := range []string{"serve", "check"} {
		r := runCLI(t, nil, cmd, "--help")
		if r.code != 0 || !strings.Contains(r.stdout, "--config=PATH") {
			t.Fatalf("%s --help: %+v", cmd, r)
		}
		for _, flag := range []string{"--url", "--token", "--admin-url", "--admin-token", "--admin-socket", "--client-config", "--json"} {
			if strings.Contains(r.stdout, flag) {
				t.Errorf("%s --help shows the client flag %s:\n%s", cmd, flag, r.stdout)
			}
		}
	}
	if r := runCLI(t, nil, "list", "--help"); !strings.Contains(r.stdout, "--token=KEY") {
		t.Errorf("list --help lacks --token:\n%s", r.stdout)
	}
}

func TestRestoreBackupHelpLeavesOutClientFlags(t *testing.T) {
	r := runCLI(t, nil, "admin", "restore-backup", "--help")
	if r.code != 0 || !strings.Contains(r.stdout, "--json") {
		t.Fatalf("admin restore-backup --help: %+v, want --json", r)
	}
	for _, flag := range []string{"--url=", "--token=", "--admin-url", "--admin-token", "--admin-socket", "--client-config", "--timeout", "--allow-http"} {
		if strings.Contains(r.stdout, flag) {
			t.Errorf("admin restore-backup --help shows %s, which it does not read:\n%s", flag, r.stdout)
		}
	}
}

func TestAdminHelpLeavesOutUserFlags(t *testing.T) {
	for _, args := range [][]string{{"admin", "--help"}, {"admin", "users", "list", "--help"}} {
		r := runCLI(t, nil, args...)
		if r.code != 0 || !strings.Contains(r.stdout, "--admin-token=TOKEN") || !strings.Contains(r.stdout, "--json") {
			t.Fatalf("%v: %+v, want the admin flags", args, r)
		}
		for _, flag := range []string{"--url=", "--token="} {
			if strings.Contains(r.stdout, flag) {
				t.Errorf("%v shows the user API flag %s:\n%s", args, flag, r.stdout)
			}
		}
	}
}

func TestRunHTTPError(t *testing.T) {
	notFound := replyWith(404, wire.ErrorResponse{Error: wire.Error{Code: "not_found", Message: "no artifact demo"}})
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/artifacts/demo": notFound,
		"GET /v1/artifacts/dmeo": notFound,
		"GET /v1/artifacts":      replyWith(200, artifact.List{Items: []artifact.View{{Slug: "demo"}, {Slug: "other"}}}),
		"DELETE /v1/artifacts/demo": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, "upstream down\n")
		},
		"POST /v1/artifacts/demo/publish": replyWith(409, wire.ErrorResponse{Error: wire.Error{Code: "version_conflict", Message: "latest is 3"}}),
		"PATCH /v1/artifacts/demo":        replyWith(429, wire.ErrorResponse{Error: wire.Error{Code: "rate_limited", Message: "slow down"}}),
		"DELETE /v1/artifacts/demo/stale": replyWith(403, wire.ErrorResponse{Error: wire.Error{Code: "forbidden", Message: "no"}}),
		"GET /v1/me":                      replyWith(401, wire.ErrorResponse{Error: wire.Error{Code: "unauthorized", Message: "invalid key"}}),
	})
	host := strings.TrimPrefix(srv.URL, "http://")
	tests := []struct {
		args     []string
		wantCode int
		want     string
	}{
		{[]string{"get", "dmeo"}, 3, "kazari: not_found: no artifact demo\ndid you mean demo?\n"},
		{[]string{"--json", "get", "demo"}, 3, `{"error":{"code":"not_found","message":"no artifact demo"}}` + "\n"},
		{[]string{"rm", "demo"}, 1, "kazari: http_502: HTTP 502 Bad Gateway from " + srv.URL + ": upstream down\n"},
		{[]string{"rollback", "demo", "2"}, 4, "kazari: version_conflict: latest is 3\n"},
		{[]string{"visibility", "demo", "public"}, 5, "kazari: rate_limited: slow down\n"},
		{[]string{"unstale", "demo"}, 6, "kazari: forbidden: no\n"},
		{[]string{"me"}, 6, "kazari: unauthorized: invalid key\ncheck KAZARI_TOKEN or run kazari login; keys are on https://" + host + "/account/\n"},
	}
	for _, tt := range tests {
		r := runCLI(t, nil, append([]string{"--url", srv.URL, "--token", "t"}, tt.args...)...)
		if r.code != tt.wantCode || r.stderr != tt.want || r.stdout != "" {
			t.Errorf("%v: %+v, want exit %d and stderr %q", tt.args, r, tt.wantCode, tt.want)
		}
	}
}

func TestRunGetStopsAtTheFilePage(t *testing.T) {
	detail := artifact.Detail{Artifact: demo, NextFilesBefore: 3, Versions: []artifact.VersionView{
		{Number: 3, Files: []artifact.FileView{{Path: "index.html"}}},
		{Number: 2},
	}}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{"GET /v1/artifacts/demo": replyWith(200, detail)})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "get", "demo", "--files")
	if r.code != 0 || !strings.Contains(r.stdout, "version 3 files:") || strings.Contains(r.stdout, "version 2 files:") ||
		!strings.Contains(r.stdout, "files_before=3") {
		t.Errorf("get: %+v", r)
	}
}

func TestRunGet(t *testing.T) {
	staleAt := t0.Add(48 * time.Hour)
	art := demo
	art.StaleAt = &staleAt
	art.Review, art.OpenThreads = true, 2
	detail := artifact.Detail{Artifact: art, Versions: []artifact.VersionView{
		{Number: 3, Label: "draft", CreatedBy: "peter", CreatedAt: t0.Add(2 * time.Hour), SizeBytes: 2048, URL: "https://demo--v3.art.test",
			Files: []artifact.FileView{{Path: "index.html", Hash: "sha256:0123456789abcdef0123", Size: 2048, ContentType: "text/html"}}},
		{Number: 2, CreatedBy: "ann", CreatedAt: t0, SizeBytes: 100, URL: "https://demo--v2.art.test"},
	}}
	var gotQuery string
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/artifacts/demo": func(w http.ResponseWriter, r *http.Request) {
			gotQuery = r.URL.RawQuery
			reply(w, 200, detail)
		},
	})
	base := []string{"--url", srv.URL, "--token", "t"}

	r := runCLI(t, nil, append(base, "get", "demo", "--files")...)
	if r.code != 0 {
		t.Fatalf("get: %+v", r)
	}
	if gotQuery != "files=true" {
		t.Errorf("query = %q", gotQuery)
	}
	want := `slug:        demo
name:        Demo page
owner:       peter
url:         https://demo.art.test
review:      on
comments:    2 open threads
visibility:  public
state:       stale
version:     2 published, 3 latest
size:        1.5 KiB
metadata:    team=web
created:     2026-10-01T14:00:00+02:00
updated:     2026-10-01T15:00:00+02:00
stale at:    2026-10-03T14:00:00+02:00

VERSION  LABEL  CREATED BY  CREATED                    SIZE   URL
3        draft  peter       2026-10-01T16:00:00+02:00  2 KiB  https://demo--v3.art.test
2 *      -      ann         2026-10-01T14:00:00+02:00  100 B  https://demo--v2.art.test

version 3 files:
PATH        SIZE   TYPE       HASH
index.html  2 KiB  text/html  sha256:0123456789ab

version 2 files:
PATH  SIZE  TYPE  HASH
`
	if diff := cmp.Diff(want, r.stdout); diff != "" {
		t.Errorf("human output (-want +got):\n%s", diff)
	}

	for _, args := range [][]string{{"--json", "get", "demo"}, {"get", "demo", "--json"}} {
		r = runCLI(t, nil, append(base, args...)...)
		var got artifact.Detail
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || r.code != 0 {
			t.Fatalf("%v: %+v: %v", args, r, err)
		}
		if diff := cmp.Diff(detail, got); diff != "" {
			t.Errorf("%v json (-want +got):\n%s", args, diff)
		}
		if !strings.HasPrefix(r.stdout, "{\n  \"artifact\"") {
			t.Errorf("json is not pretty-printed: %q", r.stdout[:20])
		}
	}

	detail.Artifact.Review = false
	if r = runCLI(t, nil, append(base, "get", "demo")...); r.code != 0 || strings.Contains(r.stdout, "review:") ||
		!strings.Contains(r.stdout, "url:         https://demo.art.test\ncomments:    2 open threads\n") {
		t.Errorf("get of an artifact with review off: %+v; want no review line between url and comments", r)
	}
}

func TestRunImportReview(t *testing.T) {
	var got map[string]any
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/artifacts": func(w http.ResponseWriter, r *http.Request) {
			got = nil
			json.NewDecoder(r.Body).Decode(&got)
			reply(w, 201, artifact.PublishResult{URL: "https://demo.art.test", Version: 1, Artifact: demo})
		},
	})
	for _, c := range []struct {
		name string
		args []string
		want map[string]any
	}{
		{"with --review", []string{"--review"}, map[string]any{"slug": "demo", "source_url": "https://src.test/", "review": true}},
		{"without it", nil, map[string]any{"slug": "demo", "source_url": "https://src.test/"}},
	} {
		args := append([]string{"--url", srv.URL, "--token", "t", "import", "--slug", "demo", "https://src.test/"}, c.args...)
		if r := runCLI(t, nil, args...); r.code != 0 {
			t.Fatalf("import %s: %+v", c.name, r)
		}
		if diff := cmp.Diff(c.want, got); diff != "" {
			t.Errorf("import %s: body (-want +got):\n%s", c.name, diff)
		}
	}
}

func TestRunListAll(t *testing.T) {
	a2 := demo
	a2.Slug, a2.Name, a2.PublishedVersion, a2.LatestVersion, a2.Visibility = "other", "", 1, 1, "unlisted"
	a2.OpenThreads = 4
	var queries []string
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/artifacts": func(w http.ResponseWriter, r *http.Request) {
			queries = append(queries, r.URL.RawQuery)
			if r.URL.Query().Get("cursor") == "" {
				reply(w, 200, artifact.List{Items: []artifact.View{demo}, NextCursor: "next"})
				return
			}
			reply(w, 200, artifact.List{Items: []artifact.View{a2}})
		},
	})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "list", "--all", "--mine", "any", "--meta", "team=web", "--stale", "exclude", "--limit", "1")
	if r.code != 0 {
		t.Fatalf("list: %+v", r)
	}
	wantQ := []string{
		"limit=1&metadata.team=web&mine=any&stale=exclude",
		"cursor=next&limit=1&metadata.team=web&mine=any&stale=exclude",
	}
	if diff := cmp.Diff(wantQ, queries); diff != "" {
		t.Errorf("queries (-want +got):\n%s", diff)
	}
	want := `SLUG   VERSION  VISIBILITY  STATE  SIZE     COMMENTS  UPDATED                    NAME
demo   2/3      public      live   1.5 KiB  -         2026-10-01T15:00:00+02:00  Demo page
other  1        unlisted    live   1.5 KiB  4         2026-10-01T15:00:00+02:00  
`
	if diff := cmp.Diff(want, r.stdout); diff != "" {
		t.Errorf("output (-want +got):\n%s", diff)
	}
	if r.stderr != "" {
		t.Errorf("stderr = %q", r.stderr)
	}

	r = runCLI(t, nil, "--url", srv.URL, "--token", "t", "list")
	if !strings.Contains(r.stderr, "more results: --cursor next") {
		t.Errorf("stderr = %q", r.stderr)
	}
}

func TestRunPublish(t *testing.T) {
	dir := writeTree(t, map[string]string{"index.html": "<h1>hi</h1>", ".DS_Store": "x"})
	res := artifact.PublishResult{URL: "https://demo.art.test", Version: 1, Artifact: demo}
	var got bundleRequest
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/artifacts": func(w http.ResponseWriter, r *http.Request) {
			got = decodeBundleRequest(t, r)
			reply(w, 201, res)
		},
	})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "publish", dir, "--slug", "demo", "--name", "Demo",
		"--label", "v1", "--visibility", "unlisted", "--meta", "team=web", "--meta", "env=prod")
	if r.code != 0 || r.stdout != "demo v1 → https://demo.art.test\n" || r.stderr != "1 file, 11 B; skipped: .DS_Store (dotfile)\n" {
		t.Fatalf("publish: %+v", r)
	}
	wantManifest := map[string]any{"slug": "demo", "name": "Demo", "label": "v1", "visibility": "unlisted",
		"metadata": map[string]any{"team": "web", "env": "prod"}}
	if diff := cmp.Diff(wantManifest, got.manifest); diff != "" {
		t.Errorf("manifest (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]string{"index.html": "<h1>hi</h1>"}, got.files); diff != "" {
		t.Errorf("bundle (-want +got):\n%s", diff)
	}

	r = runCLI(t, nil, "--url", srv.URL, "--token", "t", "--json", "publish", "--slug", "demo", dir)
	var gotRes artifact.PublishResult
	if err := json.Unmarshal([]byte(r.stdout), &gotRes); err != nil || r.code != 0 {
		t.Fatalf("publish --json: %+v: %v", r, err)
	}
	if diff := cmp.Diff(res, gotRes); diff != "" {
		t.Errorf("json (-want +got):\n%s", diff)
	}

	for _, c := range []struct {
		flag string
		want map[string]any
	}{
		{"--review", map[string]any{"slug": "demo", "review": true}},
		{"--no-review", map[string]any{"slug": "demo"}},
	} {
		if r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "publish", dir, "--slug", "demo", c.flag); r.code != 0 {
			t.Fatalf("publish %s: %+v", c.flag, r)
		}
		if diff := cmp.Diff(c.want, got.manifest); diff != "" {
			t.Errorf("publish %s: manifest (-want +got):\n%s", c.flag, diff)
		}
	}
}

func TestRunPublishEmptyDir(t *testing.T) {
	r := runCLI(t, nil, "--url", "http://unused", "--token", "t", "publish", t.TempDir(), "--slug", "demo")
	if r.code != 1 || !strings.Contains(r.stderr, "nothing to publish") {
		t.Errorf("%+v", r)
	}
}

func TestRunPublishUpdate(t *testing.T) {
	dir := writeTree(t, map[string]string{"index.html": "new", "app.js": "js"})
	existing := artifact.Detail{Artifact: demo, Versions: []artifact.VersionView{
		{Number: 3, Files: []artifact.FileView{{Path: "app.js"}, {Path: "index.html"}, {Path: "old.html"}}},
		{Number: 2, Files: []artifact.FileView{{Path: "ancient.html"}}},
	}}
	tests := []struct {
		name       string
		getStatus  int
		postStatus int
		wantSeen   []string
	}{
		{"exists", 200, 0, []string{"GET /v1/artifacts/demo", "PUT /v1/artifacts/demo"}},
		{"new", 404, 201, []string{"GET /v1/artifacts/demo", "POST /v1/artifacts"}},
		{"created concurrently", 404, 409, []string{"GET /v1/artifacts/demo", "POST /v1/artifacts", "GET /v1/artifacts/demo", "PUT /v1/artifacts/demo"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gets := 0
			var put bundleRequest
			f, srv := newFakeAPI(t, map[string]http.HandlerFunc{
				"GET /v1/artifacts/demo": func(w http.ResponseWriter, r *http.Request) {
					gets++
					if r.URL.Query().Get("files") != "true" {
						t.Errorf("get without files")
					}
					if gets == 1 && tt.getStatus == 404 {
						reply(w, 404, wire.ErrorResponse{Error: wire.Error{Code: "not_found", Message: "nope"}})
						return
					}
					reply(w, 200, existing)
				},
				"POST /v1/artifacts": func(w http.ResponseWriter, r *http.Request) {
					io.Copy(io.Discard, r.Body)
					if tt.postStatus == 409 {
						reply(w, 409, wire.ErrorResponse{Error: wire.Error{Code: "slug_taken", Message: "taken"}})
						return
					}
					reply(w, 201, artifact.PublishResult{URL: "https://demo.art.test", Version: 1})
				},
				"PUT /v1/artifacts/demo": func(w http.ResponseWriter, r *http.Request) {
					put = decodeBundleRequest(t, r)
					reply(w, 200, artifact.PublishResult{URL: "https://demo.art.test", Version: 4})
				},
			})
			r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "publish", dir, "--slug", "demo", "--update", "--label", "l")
			if r.code != 0 || !strings.HasPrefix(r.stdout, "demo v") || !strings.HasSuffix(r.stdout, " → https://demo.art.test\n") {
				t.Fatalf("%+v", r)
			}
			if diff := cmp.Diff(tt.wantSeen, f.seen); diff != "" {
				t.Errorf("requests (-want +got):\n%s", diff)
			}
			if put.method == "" {
				return
			}
			wantManifest := map[string]any{"label": "l", "expected_version": 3.0,
				"files": []any{map[string]any{"path": "old.html", "delete": true}}}
			if diff := cmp.Diff(wantManifest, put.manifest); diff != "" {
				t.Errorf("manifest (-want +got):\n%s", diff)
			}
			if put.header.Get("If-Match") != `"3"` {
				t.Errorf("If-Match = %q", put.header.Get("If-Match"))
			}
		})
	}
}

func TestRunUpdate(t *testing.T) {
	dir := writeTree(t, map[string]string{"index.html": "v2"})
	var put bundleRequest
	var jsonBody map[string]any
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"PUT /v1/artifacts/demo": func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				json.NewDecoder(r.Body).Decode(&jsonBody)
			} else {
				put = decodeBundleRequest(t, r)
			}
			reply(w, 200, artifact.PublishResult{URL: "https://demo.art.test", Version: 3})
		},
	})
	base := []string{"--url", srv.URL, "--token", "t"}
	r := runCLI(t, nil, append(base, "update", "demo", dir, "--expected", "2", "--keep-stale", "--name", "",
		"--meta", "k=v", "--delete", "a.html", "--delete", "b/c.html")...)
	if r.code != 0 || r.stdout != "demo v3 → https://demo.art.test\n" || r.stderr != "1 file, 2 B; removed: a.html, b/c.html\n" {
		t.Fatalf("%+v", r)
	}
	wantManifest := map[string]any{"name": "", "expected_version": 2.0, "keep_stale": true,
		"metadata": map[string]any{"k": "v"},
		"files":    []any{map[string]any{"path": "a.html", "delete": true}, map[string]any{"path": "b/c.html", "delete": true}}}
	if diff := cmp.Diff(wantManifest, put.manifest); diff != "" {
		t.Errorf("manifest (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]string{"index.html": "v2"}, put.files); diff != "" {
		t.Errorf("bundle (-want +got):\n%s", diff)
	}

	r = runCLI(t, nil, append(base, "update", "demo", "--delete", "a.html")...)
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if diff := cmp.Diff(map[string]any{"files": []any{map[string]any{"path": "a.html", "delete": true}}}, jsonBody); diff != "" {
		t.Errorf("json body (-want +got):\n%s", diff)
	}

	for _, c := range []struct {
		flag string
		want bool
	}{{"--review", true}, {"--no-review", false}} {
		jsonBody = nil
		r = runCLI(t, nil, append(base, "update", "demo", c.flag)...)
		if r.code != 0 || r.stdout != "demo v3 → https://demo.art.test\n" || r.stderr != "" {
			t.Errorf("update %s: %+v; want the result's line and nothing on stderr", c.flag, r)
		}
		if diff := cmp.Diff(map[string]any{"review": c.want}, jsonBody); diff != "" {
			t.Errorf("update %s: json body (-want +got):\n%s", c.flag, diff)
		}
	}
	put = bundleRequest{}
	r = runCLI(t, nil, append(base, "update", "demo", dir, "--no-review")...)
	if r.code != 0 {
		t.Fatalf("update with a directory and --no-review: %+v", r)
	}
	if diff := cmp.Diff(map[string]any{"review": false}, put.manifest); diff != "" {
		t.Errorf("update with a directory and --no-review: manifest (-want +got):\n%s", diff)
	}
	put = bundleRequest{}
	if r = runCLI(t, nil, append(base, "update", "demo", dir)...); r.code != 0 {
		t.Fatalf("update with a directory: %+v", r)
	}
	if _, sent := put.manifest["review"]; sent {
		t.Errorf("update without the flag sent review in its manifest: %v", put.manifest)
	}
}

func TestRunSimpleCommands(t *testing.T) {
	staleAt := t0
	expires := t0.Add(336 * time.Hour)
	lastUsed := t0.Add(time.Minute)
	var body string
	record := func(status int, v any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			body = strings.TrimSpace(string(b))
			if q := r.URL.RawQuery; q != "" {
				if body != "" {
					body += " "
				}
				body += "?" + q
			}
			reply(w, status, v)
		}
	}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"DELETE /v1/artifacts/demo":       record(200, wire.OK{OK: true}),
		"POST /v1/artifacts/demo/stale":   record(200, artifact.StaleResult{StaleAt: staleAt, ExpiresAt: expires, Artifact: demo}),
		"DELETE /v1/artifacts/demo/stale": record(200, demo),
		"PATCH /v1/artifacts/demo":        record(200, artifact.PublishResult{URL: demo.URL, Version: 2, Artifact: demo}),
		"PATCH /v1/artifacts/bin":         record(200, artifact.PublishResult{URL: "https://bin.art.test", Version: 2, Artifact: demo}),
		"POST /v1/artifacts/demo/publish": record(200, artifact.PublishResult{URL: demo.URL, Version: 1, Artifact: artifact.View{PublishedVersion: 1, LatestVersion: 1}}),
		"GET /v1/me":                      record(200, user.Me{Handle: "peter", Scopes: []string{"read", "write"}, Source: "api_key", QuotaBytes: 100 << 20, UsedBytes: 1536}),
		"GET /v1/me/keys":                 record(200, []user.APIKeyView{{Prefix: "abc123", Label: "laptop", Scopes: []string{"read", "write"}, CreatedAt: t0, LastUsedAt: &lastUsed}}),
		"GET /v1/artifacts/demo/files/css/site.css": func(w http.ResponseWriter, r *http.Request) {
			body = r.URL.RawQuery
			w.Header().Set("Content-Type", "text/css")
			io.WriteString(w, "body{color:red}")
		},
	})
	tests := []struct {
		args     []string
		wantOut  string
		wantBody string
	}{
		{[]string{"rm", "demo"}, "deleted demo\n", ""},
		{[]string{"rm", "demo", "--hard", "--yes"}, "purged demo\n", "?hard=true"},
		{[]string{"stale", "demo", "--grace", "336h"}, "demo is stale since 2026-10-01T14:00:00+02:00 and expires at 2026-10-15T14:00:00+02:00\n", `{"grace":"336h"}`},
		{[]string{"unstale", "demo"}, "demo is no longer stale\n", ""},
		{[]string{"visibility", "demo", "unpublished"}, "demo is now unpublished\n", `{"visibility":"unpublished"}`},
		{[]string{"restore", "bin"}, "restored bin: https://bin.art.test\n", `{"restore":true}`},
		{[]string{"rollback", "demo", "1"}, "demo now serves version 1: https://demo.art.test\n", `{"version":1}`},
		{[]string{"files", "cat", "demo", "css/site.css", "--version", "2"}, "body{color:red}", "version=2"},
		{[]string{"me"}, "handle:   peter\nadmin:    false\nscopes:   read, write\nsource:   api_key\nstorage:  1.5 KiB of 100 MiB used\n", ""},
		{[]string{"keys"}, "PREFIX  LABEL   SCOPES      SLUGS  ISSUED BY  CREATED                    LAST USED                  EXPIRES  REVOKED\n" +
			"abc123  laptop  read,write  -      -          2026-10-01T14:00:00+02:00  2026-10-01T14:01:00+02:00  -        -\n", ""},
		{[]string{"--json", "rm", "demo"}, "{\n  \"ok\": true\n}\n", ""},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			body = ""
			r := runCLI(t, nil, append([]string{"--url", srv.URL, "--token", "t"}, tt.args...)...)
			if r.code != 0 || r.stderr != "" {
				t.Fatalf("%+v", r)
			}
			if diff := cmp.Diff(tt.wantOut, r.stdout); diff != "" {
				t.Errorf("stdout (-want +got):\n%s", diff)
			}
			if body != tt.wantBody {
				t.Errorf("request body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}

func TestRunRestorePurged(t *testing.T) {
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"PATCH /v1/artifacts/gone": replyWith(http.StatusGone, wire.ErrorResponse{
			Error: wire.Error{Code: errcode.Gone, Message: `artifact "gone" was purged`}}),
	})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "restore", "gone")
	if r.code != 1 || r.stdout != "" || r.stderr != "kazari: gone: artifact \"gone\" was purged\n" {
		t.Errorf("restore of a purged artifact: %+v", r)
	}
}

func TestRunVersion(t *testing.T) {
	r := runCLI(t, nil, "version")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "kazari ") {
		t.Errorf("%+v", r)
	}
	r = runCLI(t, nil, "--json", "version")
	var info map[string]string
	if err := json.Unmarshal([]byte(r.stdout), &info); err != nil || info["version"] == "" {
		t.Errorf("%+v: %v", r, err)
	}
}

func TestRunAdmin(t *testing.T) {
	disabled := t0
	var body, query string
	record := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			body, query = strings.TrimSpace(string(b)), r.URL.RawQuery
			reply(w, 200, v)
		}
	}
	f, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/users":                    record([]user.View{{Handle: "ann", Email: "ann@x.test", Role: "admin", QuotaBytes: 1 << 30, UsedBytes: 2048, DisabledAt: &disabled, CreatedAt: t0}}),
		"POST /v1/users":                   record(user.View{Handle: "bob", Role: "member", QuotaBytes: 500 << 20, CreatedAt: t0}),
		"PATCH /v1/users/bob":              record(user.View{Handle: "bob", Role: "admin", CreatedAt: t0}),
		"POST /v1/users/bob/keys":          record(user.IssuedKey{Key: "kzk_pfx_SECRET", APIKey: user.APIKeyView{Prefix: "pfx", CreatedAt: t0}}),
		"DELETE /v1/users/bob/keys/pfx":    record(wire.OK{OK: true}),
		"POST /v1/artifacts/demo/transfer": record(demo),
		"POST /v1/artifacts/demo/hide":     record(demo),
		"GET /v1/settings":                 record(map[string]any{"server": map[string]any{"base_domain": "art.test", "listen": []string{":443"}}, "auth": map[string]any{"admin_token": "[redacted]"}, "debug": false}),
		"GET /v1/settings/sources":         record(map[string]string{"server.base_domain": "KAZARI_BASE_DOMAIN in the environment"}),
		"GET /v1/jobs":                     record([]scheduler.JobStatusView{{Name: "gc", Every: "1h0m0s", LastRun: &disabled, LastError: "disk full"}}),
		"POST /v1/jobs/gc/run":             record(wire.OK{OK: true}),
		"GET /v1/audit": record(audit.PageView{NextCursor: "c2", Events: []audit.EventView{
			{At: t0, Actor: "ann", Action: "artifact.create", Slug: "demo", Details: map[string]string{"version": "1", "a": "b"}}}}),
		"GET /v1/users/bob": record(user.View{Handle: "bob", Role: "member", CreatedAt: t0, Identities: []user.IdentityView{
			{Issuer: "https://idp.test", Subject: "sub-1", Email: "bob@x.test", LastLoginAt: &t0},
			{Issuer: "https://idp.test", Subject: "sub-2"}}}),
		"POST /v1/users/bob/identities":        record(nil),
		"POST /v1/users/bob/identities/unlink": record(nil),
		"POST /v1/users/ann/transfer":          record(artifact.Transferred{Transferred: []string{"demo", "notes"}}),
		"GET /v1/health":                       record(wire.Health{Status: "ok", Version: "1.2.3"}),
		"GET /v1/artifacts":                    record(artifact.List{Items: []artifact.View{demo}}),
		"GET /v1/views": record(views.SummaryView{From: "2026-09-30", To: "2026-10-01",
			Days:   []views.DayView{{Day: "2026-09-30"}, {Day: "2026-10-01", Views: 3, Visitors: 2, MemberViews: 1}},
			Totals: views.Totals{Views: 3, Visitors: 2, MemberViews: 1},
			Top:    []views.ArtifactTotals{{Slug: "demo", Views: 3, Visitors: 2, MemberViews: 1}}}),
		"GET /v1/artifacts/demo/views": record(views.ReportView{Slug: "demo", From: "2026-10-01", To: "2026-10-01",
			Days:    []views.DayView{{Day: "2026-10-01", Views: 3, Visitors: 2, MemberViews: 1, LinkViews: 1}},
			Totals:  views.Totals{Views: 3, Visitors: 2, MemberViews: 1, LinkViews: 1},
			Files:   []views.FileViews{{Path: "index.html", Views: 3}},
			Readers: []views.Reader{{Handle: "bob", Name: "Bob B", FirstAt: t0, LastAt: t0, Views: 1}}}),
	})
	tests := []struct {
		args       []string
		wantOut    string
		wantStderr string
		wantBody   string
		wantQuery  string
	}{
		{args: []string{"users", "list"}, wantOut: "HANDLE  EMAIL       ROLE   STATE     USED   QUOTA  LAST ACTIVE  CREATED\n" +
			"ann     ann@x.test  admin  disabled  2 KiB  1 GiB  -            2026-10-01T14:00:00+02:00\n"},
		{args: []string{"users", "create", "bob", "--quota", "500MiB", "--role", "member"},
			wantOut:  "handle:   bob\nemail:    -\nrole:     member\nstorage:  0 B of 500 MiB used\ncreated:  2026-10-01T14:00:00+02:00\n",
			wantBody: `{"handle":"bob","role":"member","quota_bytes":524288000}`},
		{args: []string{"users", "update", "bob", "--enable", "--role", "admin", "--quota", "0"},
			wantOut:  "handle:   bob\nemail:    -\nrole:     admin\nstorage:  0 B used (no quota)\ncreated:  2026-10-01T14:00:00+02:00\n",
			wantBody: `{"role":"admin","quota_bytes":0,"disabled":false}`},
		{args: []string{"keys", "issue", "bob", "--label", "ci", "--scopes", "read, write", "--expires", "720h"},
			wantOut: "kzk_pfx_SECRET\n", wantStderr: "issued key pfx for bob; the key is shown only once\n",
			wantBody: `{"label":"ci","scopes":["read","write"],"expires_in":"720h"}`},
		{args: []string{"keys", "revoke", "bob", "pfx"}, wantOut: "revoked pfx\n"},
		{args: []string{"transfer", "demo", "bob"}, wantOut: "demo now belongs to bob\n", wantBody: `{"owner":"bob"}`},
		{args: []string{"hide", "demo"}, wantOut: "demo is hidden (unpublished)\n"},
		{args: []string{"settings"}, wantOut: "auth.admin_token   = \"[redacted]\"\ndebug              = false\n" +
			"server.base_domain = \"art.test\" (KAZARI_BASE_DOMAIN in the environment)\nserver.listen      = [\":443\"]\n"},
		{args: []string{"jobs", "list"}, wantOut: "NAME  EVERY   RUNNING  LAST RUN                   NEXT RUN  LAST ERROR\n" +
			"gc    1h0m0s  false    2026-10-01T14:00:00+02:00  -         disk full\n"},
		{args: []string{"jobs", "run", "gc"}, wantOut: "triggered gc\n"},
		{args: []string{"audit", "--since", "2026-10-01T00:00:00+02:00", "--slug", "demo", "--limit", "5"},
			wantOut: "AT                         ACTOR  ACTION           SLUG  SUBJECT  DETAILS\n" +
				"2026-10-01T14:00:00+02:00  ann    artifact.create  demo  -        a=b, version=1\n",
			wantStderr: "more results: --cursor c2\n",
			wantQuery:  "limit=5&since=2026-10-01T00%3A00%3A00%2B02%3A00&slug=demo"},
		{args: []string{"audit", "--until", "2026-10-02T00:00:00Z", "--actor", "ann", "--subject", "bob", "--action", "artifact.", "--action", "key.issue", "--cursor", "c1"},
			wantOut: "AT                         ACTOR  ACTION           SLUG  SUBJECT  DETAILS\n" +
				"2026-10-01T14:00:00+02:00  ann    artifact.create  demo  -        a=b, version=1\n",
			wantStderr: "more results: --cursor c2\n",
			wantQuery:  "action=artifact.&action=key.issue&actor=ann&cursor=c1&subject=bob&until=2026-10-02T00%3A00%3A00Z"},
		{args: []string{"users", "transfer", "ann", "bob"}, wantOut: "2 artifacts of ann now belong to bob\ndemo\nnotes\n",
			wantBody: `{"owner":"bob"}`},
		// Linked by hand, not yet signed in: no last sign-in.
		{args: []string{"identities", "list", "bob"}, wantOut: "ISSUER            SUBJECT  EMAIL       LAST SIGN-IN\n" +
			"https://idp.test  sub-1    bob@x.test  2026-10-01T14:00:00+02:00\n" +
			"https://idp.test  sub-2    -           -\n"},
		{args: []string{"users", "create", "bob", "--name", "Bob B", "--email", "bob@x.test"},
			wantOut:  "handle:   bob\nemail:    -\nrole:     member\nstorage:  0 B of 500 MiB used\ncreated:  2026-10-01T14:00:00+02:00\n",
			wantBody: `{"handle":"bob","email":"bob@x.test","display_name":"Bob B"}`},
		{args: []string{"users", "update", "bob", "--name", "Robert"},
			wantOut:  "handle:   bob\nemail:    -\nrole:     admin\nstorage:  0 B used (no quota)\ncreated:  2026-10-01T14:00:00+02:00\n",
			wantBody: `{"display_name":"Robert"}`},
		{args: []string{"users", "update", "bob", "--name", ""},
			wantOut:  "handle:   bob\nemail:    -\nrole:     admin\nstorage:  0 B used (no quota)\ncreated:  2026-10-01T14:00:00+02:00\n",
			wantBody: `{"display_name":""}`},
		{args: []string{"identities", "link", "bob", "--issuer", "https://idp.test", "--subject", "sub-1", "--email", "bob@x.test"},
			wantOut: "linked sub-1 to bob\n", wantBody: `{"issuer":"https://idp.test","subject":"sub-1","email":"bob@x.test"}`},
		{args: []string{"identities", "unlink", "bob", "--issuer", "https://idp.test", "--subject", "sub-1"},
			wantOut: "unlinked sub-1 from bob\n", wantBody: `{"issuer":"https://idp.test","subject":"sub-1"}`},
		{args: []string{"health"}, wantOut: "ok (server 1.2.3)\n"},
		{args: []string{"artifacts", "list", "--deleted", "only", "--search", "q3 report", "--visibility", "members", "--owner", "peter"},
			wantQuery: "deleted=only&owner=peter&q=q3+report&visibility=members",
			wantOut: "OWNER  SLUG  VERSION  VISIBILITY  STATE  SIZE     COMMENTS  UPDATED                    NAME\n" +
				"peter  demo  2/3      public      live   1.5 KiB  -         2026-10-01T15:00:00+02:00  Demo page\n"},
		{args: []string{"views", "--days", "2"}, wantQuery: "days=2",
			wantOut: "2026-09-30 to 2026-10-01: 3 views, 2 daily visitors, 1 by members, 0 by share link\n\n" +
				"SLUG  VIEWS  VISITORS  MEMBERS  SHARE LINKS\n" +
				"demo  3      2         1        0\n\n" +
				"DAY         VIEWS  VISITORS\n" +
				"2026-10-01  3      2\n"},
		{args: []string{"views", "demo", "--days", "1"}, wantQuery: "days=1",
			wantOut: "demo, 2026-10-01 to 2026-10-01: 3 views, 2 daily visitors, 1 by members, 1 by share link\n\n" +
				"FILE        VIEWS\n" +
				"index.html  3\n\n" +
				"DAY         VIEWS  VISITORS\n" +
				"2026-10-01  3      2\n\n" +
				"READER  NAME   VIEWS  FIRST OPENED               LAST OPENED\n" +
				"bob     Bob B  1      2026-10-01T14:00:00+02:00  2026-10-01T14:00:00+02:00\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			body, query = "", ""
			r := runCLI(t, nil, append([]string{"--admin-url", srv.URL, "--admin-token", "adm", "admin"}, tt.args...)...)
			if r.code != 0 {
				t.Fatalf("%+v", r)
			}
			if diff := cmp.Diff(tt.wantOut, r.stdout); diff != "" {
				t.Errorf("stdout (-want +got):\n%s", diff)
			}
			if r.stderr != tt.wantStderr {
				t.Errorf("stderr = %q, want %q", r.stderr, tt.wantStderr)
			}
			if body != tt.wantBody {
				t.Errorf("body = %s, want %s", body, tt.wantBody)
			}
			if query != tt.wantQuery {
				t.Errorf("query = %s, want %s", query, tt.wantQuery)
			}
		})
	}
	for _, a := range f.auth {
		if a != "Bearer adm" {
			t.Errorf("Authorization = %q", a)
		}
	}

	r := runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "audit", "--since", "24h")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	q, _ := url.ParseQuery(query)
	since, err := time.Parse(time.RFC3339, q.Get("since"))
	if err != nil || !since.Equal(t0.Add(-24*time.Hour)) {
		t.Errorf("since query = %q (%v)", query, err)
	}
	if r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "audit", "--since", "3d"); r.code != 0 {
		t.Errorf("admin audit --since 3d: %+v", r)
	} else {
		q, _ = url.ParseQuery(query)
		if since, err := time.Parse(time.RFC3339, q.Get("since")); err != nil || !since.Equal(t0.Add(-72*time.Hour)) {
			t.Errorf("admin audit --since 3d: since query = %q (%v), want three days ago", query, err)
		}
	}

	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "--json", "admin", "keys", "issue", "bob")
	if strings.Count(r.stdout, "kzk_pfx_SECRET") != 1 || strings.Contains(r.stdout+r.stderr, "adm\"") {
		t.Errorf("%+v", r)
	}
}

// Other members write these fields, so escapes must not reach the terminal
// nor line breaks fake rows.
func TestRunGetTerminalSafe(t *testing.T) {
	art := demo
	art.Name = "Demo\x1b]52;c;cm0gLXJmIH4=\x07 page"
	art.Description = "line one\nslug:        forged\t\u202egnp.exe"
	art.Metadata = map[string]string{"team": "web\x1b[2J"}
	detail := artifact.Detail{Artifact: art, Versions: []artifact.VersionView{
		{Number: 2, Label: "v\x9b31m", CreatedBy: "ann", CreatedAt: t0, SizeBytes: 100, URL: "https://demo--v2.art.test"},
	}}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{"GET /v1/artifacts/demo": replyWith(200, detail)})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "get", "demo")
	if r.code != 0 {
		t.Fatalf("get: %+v", r)
	}
	if strings.ContainsAny(r.stdout, "\x1b\x07\u009b\u202e") {
		t.Errorf("control characters reached the output: %q", r.stdout)
	}
	for _, want := range []string{
		"  Demo\uFFFD]52;c;cm0gLXJmIH4=\uFFFD page\n",
		"  line one slug:        forged \uFFFDgnp.exe\n",
		"  team=web\uFFFD[2J\n",
		"2 *      v\uFFFD31m",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, r.stdout)
		}
	}
}

func TestTableCellsStayOnOneLine(t *testing.T) {
	report := views.ReportView{Slug: "demo", From: "2026-10-01", To: "2026-10-01",
		Files:   []views.FileViews{{Path: "a\tb\nc.html", Views: 3}},
		Readers: []views.Reader{{Handle: "bob", Name: "Bob\nB\tX", FirstAt: t0, LastAt: t0, Views: 1}}}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{"GET /v1/artifacts/demo/views": replyWith(200, report)})
	r := runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "views", "demo")
	want := "demo, 2026-10-01 to 2026-10-01: 0 views, 0 daily visitors, 0 by members, 0 by share link\n\n" +
		"FILE        VIEWS\n" +
		"a b c.html  3\n\n" +
		"READER  NAME     VIEWS  FIRST OPENED               LAST OPENED\n" +
		"bob     Bob B X  1      2026-10-01T14:00:00+02:00  2026-10-01T14:00:00+02:00\n"
	if r.code != 0 || r.stdout != want {
		t.Errorf("admin views demo with a tab and a newline in a path and a name: %+v\nwant stdout\n%s", r, want)
	}
}

// A failed edit quotes the current lines of a file another member may have
// written, so the error text is as untrusted as a table cell.
func TestErrorMessageTerminalSafe(t *testing.T) {
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/artifacts/demo/edit": replyWith(409, wire.ErrorResponse{Error: wire.Error{
			Code:    "anchor_mismatch\x1b[2K",
			Message: "line 1 is now 1:e9af|<h1>x\x1b]52;c;QQ==\x07\x1b[1A\r\u202ey\u009bz</h1>\nread the file again",
		}}),
	})
	for _, args := range [][]string{
		{"edit", "demo", "index.html", "--start", "1:0000", "--new", "x"},
		{"--json", "edit", "demo", "index.html", "--start", "1:0000", "--new", "x"},
	} {
		r := runCLI(t, nil, append([]string{"--url", srv.URL, "--token", "t"}, args...)...)
		if r.code != exitError {
			t.Fatalf("%v: %+v", args, r)
		}
		want := "kazari: anchor_mismatch\uFFFD[2K: line 1 is now 1:e9af|<h1>x\uFFFD]52;c;QQ==\uFFFD\uFFFD[1A\uFFFD\uFFFDy\uFFFDz</h1>\nread the file again\n"
		if args[0] == "--json" {
			want = `{"error":{"code":"anchor_mismatch\u001b[2K","message":"line 1 is now 1:e9af|<h1>x\u001b]52;c;QQ==\u0007\u001b[1A\r` +
				"\uFFFDy\uFFFDz</h1>\\nread the file again\"}}\n"
		}
		if r.stderr != want {
			t.Errorf("%v: stderr\n got %q\nwant %q", args, r.stderr, want)
		}
	}
}

// A short body that is not the API's error shape is quoted in the message.
func TestErrorBodyTerminalSafe(t *testing.T) {
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/artifacts/demo": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, "bad\x1b[2J gateway\xff")
		},
	})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "get", "demo")
	if want := "kazari: http_502: HTTP 502 Bad Gateway from " + srv.URL + ": bad\uFFFD[2J gateway\uFFFD\n"; r.code != exitError || r.stderr != want {
		t.Errorf("code %d, stderr\n got %q\nwant %q", r.code, r.stderr, want)
	}
}

// The import report holds URLs and text taken from a third-party page.
func TestImportReportTerminalSafe(t *testing.T) {
	res := artifact.PublishResult{URL: "https://demo.art.test", Import: &artifact.ImportReportView{
		Source: "https://src.test/\x1b[2J",
		Skipped: []artifact.SkippedFetch{
			{URL: "https://src.test/a\u009b31m\u202egnp.exe", Reason: "too large\x07"},
		},
		Notes: []string{"note\x1b]0;title\x07 text"},
	}}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{"POST /v1/artifacts": replyWith(201, res)})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "import", "--slug", "demo", "https://src.test/")
	if r.code != 0 {
		t.Fatalf("import: %+v", r)
	}
	want := "https://demo.art.test\n" +
		"1 files from https://src.test/\uFFFD[2J; 0 scripts removed\n" +
		"left remote: https://src.test/a\uFFFD31m\uFFFDgnp.exe (too large\uFFFD)\n" +
		"note: note\uFFFD]0;title\uFFFD text\n"
	if r.stdout != want {
		t.Errorf("stdout\n got %q\nwant %q", r.stdout, want)
	}
}

func TestRunEdit(t *testing.T) {
	var got artifact.EditBody
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/artifacts/demo/edit": func(w http.ResponseWriter, r *http.Request) {
			got = artifact.EditBody{}
			json.NewDecoder(r.Body).Decode(&got)
			reply(w, 200, artifact.EditResult{URL: "https://demo.art.test", Version: 4, Path: "index.html", Edits: []artifact.EditOutcome{
				{Match: "indentation", Replacements: 1, StartLine: 3, EndLine: 4},
				{Match: "exact", Replacements: 2, StartLine: 9, EndLine: 8},
			}})
		},
		"GET /v1/skill": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			io.WriteString(w, "---\nname: kazari\n---\n")
		},
		"GET /v1/artifacts/demo/files/index.html": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, r.URL.RawQuery)
		},
	})
	base := []string{"--url", srv.URL, "--token", "t"}

	r := runCLI(t, nil, append(base, "edit", "demo", "index.html", "--old", "Q3", "--new", "Q4", "--all", "--expected", "3", "--label", "q4")...)
	want := "demo v4 → https://demo.art.test\nedit 1: lines 3-4 (indentation)\nedit 2: removed at line 9 (exact, 2 places)\n"
	if r.code != 0 || r.stdout != want {
		t.Fatalf("edit = %+v", r)
	}
	if diff := cmp.Diff(artifact.EditBody{Path: "index.html", Label: "q4", ExpectedVersion: 3,
		Edits: []artifact.Edit{{OldText: "Q3", NewText: "Q4", ReplaceAll: true}}}, got); diff != "" {
		t.Errorf("request (-want +got):\n%s", diff)
	}

	r = runCLI(t, nil, append(base, "edit", "demo", "index.html", "--start", "3:abcd", "--end", "4:0123", "--new", "")...)
	if r.code != 0 || len(got.Edits) != 1 || got.Edits[0] != (artifact.Edit{Start: "3:abcd", End: "4:0123"}) {
		t.Errorf("anchor edit = %+v, request %+v", r, got)
	}

	file := filepath.Join(t.TempDir(), "edits.json")
	if err := os.WriteFile(file, []byte(`[{"old_text":"a","new_text":"b"},{"old_text":"c","new_text":""}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	r = runCLI(t, nil, append(base, "edit", "demo", "index.html", "--edits", file)...)
	if r.code != 0 || len(got.Edits) != 2 || got.Edits[1].OldText != "c" {
		t.Errorf("edits file = %+v, request %+v", r, got)
	}

	for _, args := range [][]string{
		{"edit", "demo", "index.html", "--new", "x"},
		{"edit", "demo", "index.html", "--old", "x"},
		{"edit", "demo", "index.html", "--edits", file, "--old", "x"},
		{"edit", "demo"},
	} {
		if r := runCLI(t, nil, append(base, args...)...); r.code != 2 {
			t.Errorf("%v: code %d, want 2 (%s)", args, r.code, r.stderr)
		}
	}

	if r := runCLI(t, nil, append(base, "skill")...); r.code != 0 || r.stdout != "---\nname: kazari\n---\n" {
		t.Errorf("skill = %+v", r)
	}
	if r := runCLI(t, nil, append(base, "files", "cat", "demo", "index.html", "--anchors", "--version", "2")...); r.code != 0 ||
		r.stdout != "anchors=true&version=2" {
		t.Errorf("files cat --anchors = %+v", r)
	}
}
