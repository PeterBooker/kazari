package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.yaml.in/yaml/v4"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/units"
)

func valid() Config {
	c := Default()
	c.BaseDomain = "art.kazari.test"
	c.DataDir = "/var/lib/kazari"
	c.Auth.AdminToken = "admin-secret-0123456789abcdef0123"
	c.TLS.Email = "ops@kazari.test"
	c.TLS.DNS.APIToken = "dns-secret"
	return c
}

const testAdminToken = "adm-0123456789abcdef0123456789ab"

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func writeYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultValid(t *testing.T) {
	tests := map[string]func(*Config){
		"acme":                  func(*Config) {},
		"proxy mode":            func(c *Config) { c.Listen.ProxyMode = true; c.TLS.Email = ""; c.TLS.DNS.APIToken = "" },
		"self-signed":           func(c *Config) { c.TLS.Mode = "self-signed"; c.TLS.Email = "" },
		"acme without email":    func(c *Config) { c.TLS.Email = "" },
		"placeholder-like name": func(c *Config) { c.BaseDomain = "art.myexample.com" },
		"route53":               func(c *Config) { c.TLS.DNSProvider = "route53"; c.TLS.DNS.APIToken = "" },
		"ovh":                   func(c *Config) { c.TLS.DNSProvider = "ovh"; c.TLS.DNS.APIToken = "a:b:c" },
		"namecheap":             func(c *Config) { c.TLS.DNSProvider = "namecheap"; c.TLS.DNS.User = "ann" },
		"duckdns":               func(c *Config) { c.TLS.DNSProvider = "duckdns" },
		"self":                  func(c *Config) { c.TLS.DNSProvider = "self"; c.TLS.DNS.APIToken = "" },
		"self on one address": func(c *Config) {
			c.TLS.DNSProvider, c.TLS.DNS.APIToken, c.Listen.DNS = "self", "", "203.0.113.10:53"
		},
		"listen.dns unread": func(c *Config) { c.Listen.DNS = "53" },
		"no admin token or http listener": func(c *Config) {
			c.Auth.AdminToken = ""
			c.Listen.HTTP = ""
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			c := valid()
			mutate(&c)
			if err := c.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestDefaultNotShared(t *testing.T) {
	a := Default()
	a.Serve.ReservedSlugs[0] = "changed"
	if b := Default(); b.Serve.ReservedSlugs[0] != "api" {
		t.Fatalf("Default shares the reserved slug slice: got %q", b.Serve.ReservedSlugs[0])
	}
}

// ownDomain replaces the shipped placeholder domain, which fails validation by design.
var ownDomain = map[string]string{"KAZARI_BASE_DOMAIN": "art.kazari.test"}

func TestExampleFile(t *testing.T) {
	const path = "../../deploy/kazari.reference.yaml"
	got, err := LoadWith(path, env(map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "tok", "KAZARI_BASE_DOMAIN": "art.kazari.test"}))
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}

	if got.Limits.MaxVersionBytes != 50*units.MiB {
		t.Errorf("MaxVersionBytes = %v", got.Limits.MaxVersionBytes)
	}
	if got.Limits.MaxFiles != 2000 {
		t.Errorf("MaxFiles = %d", got.Limits.MaxFiles)
	}
	if got.Lifecycle.DefaultGrace.Std() != 14*24*time.Hour {
		t.Errorf("DefaultGrace = %v", got.Lifecycle.DefaultGrace)
	}
	if got.Serve.CSP != DefaultCSP {
		t.Errorf("CSP = %q", got.Serve.CSP)
	}
	if got.Auth.OIDC != nil {
		t.Errorf("OIDC = %+v, want nil", got.Auth.OIDC)
	}

	want := Default()
	want.BaseDomain = "art.kazari.test"
	want.TLS.DNS.APIToken = "tok"
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("example differs from Default (-want +got):\n%s", diff)
	}
}

func TestExampleFilesKeepPlaceholder(t *testing.T) {
	for _, path := range []string{"../../deploy/kazari.reference.yaml", "../../deploy/kazari.yaml"} {
		_, err := LoadWith(path, env(map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "tok"}))
		if want := "base_domain: art.example.com is the example placeholder"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("LoadWith(%s) = %v, want %q", path, err, want)
		}
	}
}

func TestExampleFileUnsetSecret(t *testing.T) {
	_, err := LoadWith("../../deploy/kazari.reference.yaml", env(ownDomain))
	want := "${KAZARI_TLS_DNS_API_TOKEN} is not set; set KAZARI_TLS_DNS_API_TOKEN, or KAZARI_TLS_DNS_API_TOKEN_FILE to a file that holds it"
	if err == nil || !strings.HasPrefix(err.Error(), "config: ../../deploy/kazari.reference.yaml: line ") || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestShippedFilesTakeSecretFiles(t *testing.T) {
	token := filepath.Join(t.TempDir(), "dns-token")
	if err := os.WriteFile(token, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../../deploy/kazari.reference.yaml", "../../deploy/kazari.yaml"} {
		c, err := LoadWith(path, env(map[string]string{"KAZARI_BASE_DOMAIN": "art.kazari.test", "KAZARI_TLS_DNS_API_TOKEN_FILE": token}))
		if err != nil || c.TLS.DNS.APIToken != "from-file" {
			t.Errorf("LoadWith(%s) with KAZARI_TLS_DNS_API_TOKEN_FILE = token %q, %v; want from-file", path, c.TLS.DNS.APIToken, err)
		}
	}
}

func TestShortFile(t *testing.T) {
	got, err := LoadWith("../../deploy/kazari.yaml", env(map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "tok", "KAZARI_BASE_DOMAIN": "art.kazari.test"}))
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	want := Default()
	want.BaseDomain = "art.kazari.test"
	want.TLS.DNS.APIToken = "tok"
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("short file differs from Default plus the required keys (-want +got):\n%s", diff)
	}
	_, err = LoadWith("../../deploy/kazari.yaml", env(map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "", "KAZARI_BASE_DOMAIN": "art.kazari.test"}))
	if err == nil || !strings.Contains(err.Error(), "tls.dns.api_token: required") {
		t.Errorf("empty token: err = %v", err)
	}
}

func TestLocal(t *testing.T) {
	_, _, err := LoadLocal(filepath.Join(t.TempDir(), "none"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("LoadLocal with a named, missing dotenv file: err = %v", err)
	}
	got, err := LoadWithBase(Local(), "", env(nil))
	if err != nil {
		t.Fatalf("Local does not validate: %v", err)
	}
	checks := []struct {
		name      string
		got, want any
	}{
		{"base_domain", got.BaseDomain, "kazari.localhost"},
		{"data_dir", got.DataDir, "./.data"},
		{"external_scheme", got.ExternalScheme, "http"},
		{"external_port", got.ExternalPort, 8080},
		{"listen.http", got.Listen.HTTP, "127.0.0.1:8080"},
		{"listen.proxy_mode", got.Listen.ProxyMode, true},
		{"listen.client_ip_header", got.Listen.ClientIPHeader, "X-Real-IP"},
		{"tls.mode", got.TLS.Mode, "self-signed"},
		{"auth.admin_token", got.Auth.AdminToken, ""},
		{"admin.socket", got.AdminSocketPath(), ".data/admin.sock"},
		{"log.level", got.Log.Level, "debug"},
		{"backup.max_age", got.Backup.MaxAge, units.Duration(0)},
	}
	for _, ch := range checks {
		if diff := cmp.Diff(ch.want, ch.got); diff != "" {
			t.Errorf("%s mismatch (-want +got):\n%s", ch.name, diff)
		}
	}

	got, err = LoadWithBase(Local(), "", env(map[string]string{"KAZARI_DATA_DIR": "/srv/k", "KAZARI_LISTEN_HTTP": ":8080"}))
	if err != nil || got.DataDir != "/srv/k" || got.Listen.HTTP != ":8080" || got.AdminSocketPath() != "/srv/k/admin.sock" {
		t.Errorf("overrides on the preset = %+v, %v", got, err)
	}
}

func TestAdminSocketPath(t *testing.T) {
	c := valid()
	tests := []struct{ socket, want string }{
		{"admin.sock", "/var/lib/kazari/admin.sock"},
		{"/run/kazari/admin.sock", "/run/kazari/admin.sock"},
		{"", ""},
	}
	for _, tt := range tests {
		c.Admin.Socket = tt.socket
		if got := c.AdminSocketPath(); got != tt.want {
			t.Errorf("socket %q: AdminSocketPath = %q, want %q", tt.socket, got, tt.want)
		}
	}
}

func TestSecretFromFile(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "dns-token")
	if err := os.WriteFile(tokenFile, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadWith("", env(map[string]string{
		"KAZARI_BASE_DOMAIN": "demo.test", "KAZARI_DATA_DIR": dir, "KAZARI_TLS_EMAIL": "ops@demo.test",
		"KAZARI_TLS_DNS_API_TOKEN_FILE": tokenFile,
	}))
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if c.TLS.DNS.APIToken != "from-file" {
		t.Errorf("api token from file = %q, want from-file without the newline", c.TLS.DNS.APIToken)
	}

	c, err = LoadWith("", env(map[string]string{
		"KAZARI_BASE_DOMAIN": "demo.test", "KAZARI_DATA_DIR": dir, "KAZARI_TLS_EMAIL": "ops@demo.test",
		"KAZARI_TLS_DNS_API_TOKEN": "direct", "KAZARI_TLS_DNS_API_TOKEN_FILE": tokenFile, "KAZARI_BASE_DOMAIN_FILE": tokenFile,
	}))
	if err != nil || c.TLS.DNS.APIToken != "direct" || c.BaseDomain != "demo.test" {
		t.Errorf("precedence: token %q, base %q, %v", c.TLS.DNS.APIToken, c.BaseDomain, err)
	}

	// deploy/kazari.env.example ships the plain variable empty.
	for _, path := range []string{"", filepath.Join("..", "..", "deploy", "kazari.yaml")} {
		c, err = LoadWith(path, env(map[string]string{
			"KAZARI_BASE_DOMAIN": "demo.test", "KAZARI_DATA_DIR": dir, "KAZARI_TLS_EMAIL": "ops@demo.test",
			"KAZARI_TLS_DNS_API_TOKEN": "", "KAZARI_TLS_DNS_API_TOKEN_FILE": tokenFile,
		}))
		if err != nil || c.TLS.DNS.APIToken != "from-file" {
			t.Errorf("LoadWith(%q) with the variable empty and its file set: token %q, %v; want from-file", path, c.TLS.DNS.APIToken, err)
		}
	}

	_, err = LoadWith("", env(map[string]string{"KAZARI_TLS_DNS_API_TOKEN_FILE": filepath.Join(dir, "missing")}))
	if err == nil || !strings.Contains(err.Error(), "KAZARI_TLS_DNS_API_TOKEN_FILE") {
		t.Errorf("missing file: err = %v", err)
	}
}

func TestPeek(t *testing.T) {
	path := writeYAML(t, "base_domain: art.kazari.test\ndata_dir: /srv/kazari\ntls:\n  dns:\n    api_token: ${KAZARI_TLS_DNS_API_TOKEN}\n")
	c, err := Peek(path, env(nil))
	if err != nil {
		t.Fatalf("Peek with an unset secret: %v", err)
	}
	if c.DataDir != "/srv/kazari" || c.TLS.DNS.APIToken != "" || c.AdminSocketPath() != "/srv/kazari/admin.sock" {
		t.Errorf("Peek = data %q, token %q, socket %q", c.DataDir, c.TLS.DNS.APIToken, c.AdminSocketPath())
	}
	c, err = Peek(path, env(map[string]string{"KAZARI_ADMIN_SOCKET": "/run/kazari.sock"}))
	if err != nil || c.AdminSocketPath() != "/run/kazari.sock" {
		t.Errorf("Peek with an override = %q, %v", c.AdminSocketPath(), err)
	}
	if _, err := Peek(filepath.Join(t.TempDir(), "nope.yaml"), env(nil)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Peek of a missing file: err = %v", err)
	}
}

func TestLoadNoFile(t *testing.T) {
	_, err := LoadWith("", env(nil))
	if err == nil || !strings.Contains(err.Error(), "base_domain: required") {
		t.Fatalf("err = %v, want base_domain: required", err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := LoadWith(filepath.Join(t.TempDir(), "nope.yaml"), env(nil))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want not exist", err)
	}
}

func TestLoadUnknownKey(t *testing.T) {
	path := writeYAML(t, `
base_domain: art.kazari.test
colour: blue

listen:
  htps: ":443"
`)
	_, err := LoadWith(path, env(nil))
	if err == nil {
		t.Fatal("want error for unknown keys")
	}
	for _, k := range []string{path + ": line 3: unknown key colour", path + ": line 6: unknown key listen.htps"} {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("error %q does not name %s", err, k)
		}
	}
}

func TestLoadUnknownKeyMerged(t *testing.T) {
	path := writeYAML(t, "listen: &l\n  https: \":443\"\nadmin:\n  <<: *l\n")
	_, err := LoadWith(path, env(nil))
	if want := path + ": line 2: unknown key admin.https"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestLoadTypeErrors(t *testing.T) {
	path := writeYAML(t, `

base_domain: [a, b]
limits:
  max_files: lots
  max_version_bytes: 50 megs
listen:
  proxy_mode: maybe
serve:
  reserved_slugs: [api, {a: b}]
auth: on
`)
	_, err := LoadWith(path, env(nil))
	if err == nil {
		t.Fatal("LoadWith: want errors")
	}
	for _, want := range []string{
		path + ": line 3: base_domain: want a string, got a list",
		path + `: line 5: limits.max_files: want a whole number, got "lots"`,
		path + `: line 6: limits.max_version_bytes: invalid size "50 megs"`,
		path + `: line 8: listen.proxy_mode: want true or false, got "maybe"`,
		path + ": line 10: serve.reserved_slugs: cannot construct !!map into string",
		path + `: line 11: auth: want a mapping of keys, got "on"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LoadWith error does not contain %q:\n%v", want, err)
		}
	}
}

func TestLoadUnknownKeySuggests(t *testing.T) {
	path := writeYAML(t, "base_domian: art.kazari.test\nlisten:\n  proxy-mode: true\nzzz: 1\n")
	_, err := LoadWith(path, env(nil))
	for _, want := range []string{
		"line 1: unknown key base_domian; did you mean base_domain?",
		"line 3: unknown key listen.proxy-mode; did you mean listen.proxy_mode?",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("LoadWith error = %v, want it to contain %q", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), "zzz; did you mean") {
		t.Errorf("LoadWith error = %v, want no suggestion for zzz", err)
	}
}

func TestLoadOIDCMapping(t *testing.T) {
	base := `
base_domain: art.kazari.test
data_dir: /data
tls:
  mode: self-signed
auth:
  oidc:
    issuer: https://accounts.google.com
    client_id: id
    client_secret: secret
`
	tests := []struct {
		name  string
		extra string
		want  bool
	}{
		{"default", "", true},
		{"explicit false", "    auto_provision: false\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := LoadWith(writeYAML(t, base+tt.extra), env(nil))
			if err != nil {
				t.Fatalf("LoadWith: %v", err)
			}
			if c.Auth.OIDC == nil {
				t.Fatal("OIDC is nil")
			}
			if c.Auth.OIDC.AutoProvision != tt.want {
				t.Errorf("AutoProvision = %v, want %v", c.Auth.OIDC.AutoProvision, tt.want)
			}
		})
	}
}

func TestLoadOIDCAbsent(t *testing.T) {
	tests := map[string]string{
		"no auth":       "",
		"auth only":     "auth:\n  write_policy: owner\n",
		"null oidc":     "auth:\n  oidc:\n",
		"empty mapping": "auth: {}\n",
	}
	for name, extra := range tests {
		t.Run(name, func(t *testing.T) {
			c, err := LoadWith(writeYAML(t, "base_domain: localhost\ndata_dir: /d\ntls:\n  mode: self-signed\n"+extra), env(nil))
			if err != nil {
				t.Fatalf("LoadWith: %v", err)
			}
			if c.Auth.OIDC != nil {
				t.Errorf("OIDC = %+v, want nil", c.Auth.OIDC)
			}
		})
	}
}

func TestLoadScalars(t *testing.T) {
	path := writeYAML(t, `
base_domain: localhost
data_dir: /d
tls:
  mode: self-signed
limits:
  max_chunk_bytes: 1048576
  max_file_bytes: "2 MiB"
  upload_ttl: 1d12h
lifecycle:
  default_grace: 14d
serve:
  reserved_slugs:
    - api
    - mcp
`)
	c, err := LoadWith(path, env(nil))
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	checks := []struct {
		name      string
		got, want any
	}{
		{"limits.max_chunk_bytes", c.Limits.MaxChunkBytes, units.MiB},
		{"limits.max_file_bytes", c.Limits.MaxFileBytes, 2 * units.MiB},
		{"limits.upload_ttl", c.Limits.UploadTTL, units.Duration(36 * time.Hour)},
		{"lifecycle.default_grace", c.Lifecycle.DefaultGrace, units.Duration(14 * 24 * time.Hour)},
		{"serve.reserved_slugs", c.Serve.ReservedSlugs, []string{"api", "mcp"}},
		{"limits.max_version_bytes default", c.Limits.MaxVersionBytes, 50 * units.MiB},
		{"lifecycle.keep_versions default", c.Lifecycle.KeepVersions, artifact.DefaultKeepVersions},
	}
	for _, ch := range checks {
		if diff := cmp.Diff(ch.want, ch.got); diff != "" {
			t.Errorf("%s mismatch (-want +got):\n%s", ch.name, diff)
		}
	}
}

func TestLoadEmptyFile(t *testing.T) {
	c, err := LoadWith(writeYAML(t, "# nothing but a comment\n"), env(map[string]string{
		"KAZARI_BASE_DOMAIN": "localhost", "KAZARI_DATA_DIR": "/d", "KAZARI_TLS_MODE": "self-signed",
	}))
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if c.BaseDomain != "localhost" || c.Limits.MaxFiles != 2000 {
		t.Errorf("got %+v", c)
	}
}

func TestLoadBadYAML(t *testing.T) {
	path := writeYAML(t, "base_domain: [unclosed\n")
	_, err := LoadWith(path, env(nil))
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want a YAML error naming %s", err, path)
	}
}

func TestEnvOverrides(t *testing.T) {
	vars := map[string]string{
		"KAZARI_BASE_DOMAIN":              "demo.test",
		"KAZARI_DATA_DIR":                 "/srv/kazari",
		"KAZARI_LISTEN_PROXY_MODE":        "true",
		"KAZARI_LISTEN_HTTP":              "127.0.0.1:8080",
		"KAZARI_LISTEN_CLIENT_IP_HEADER":  "X-Forwarded-For",
		"KAZARI_LIMITS_MAX_FILES":         "10",
		"KAZARI_LIMITS_MAX_VERSION_BYTES": "1GiB",
		"KAZARI_LIFECYCLE_DEFAULT_GRACE":  "7d",
		"KAZARI_LIFECYCLE_KEEP_VERSIONS":  "0",
		"KAZARI_SERVE_RESERVED_SLUGS":     "api, mcp ,admin",
		"KAZARI_SERVE_COMPRESSION_CACHE":  "2.5%",
		"KAZARI_TLS_DNS_API_TOKEN":        "dns",
		"KAZARI_AUTH_ADMIN_TOKEN":         testAdminToken,
		"KAZARI_AUTH_OIDC_ISSUER":         "https://accounts.google.com",
		"KAZARI_AUTH_OIDC_CLIENT_ID":      "cid",
		"KAZARI_AUTH_OIDC_CLIENT_SECRET":  "csecret",
		"KAZARI_EXTERNAL_PORT":            "8080",

		"KAZARI_AUTH_TOKENS_ACCESS_TTL":           "30m",
		"KAZARI_AUTH_TOKENS_REFRESH_TTL":          "180d",
		"KAZARI_AUTH_TOKENS_REFRESH_REUSE_WINDOW": "0",
		"KAZARI_AUTH_TOKENS_MAX_KEY_TTL":          "365d",
	}
	c, err := LoadWith("", env(vars))
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	checks := []struct {
		name      string
		got, want any
	}{
		{"base_domain", c.BaseDomain, "demo.test"},
		{"data_dir", c.DataDir, "/srv/kazari"},
		{"listen.proxy_mode", c.Listen.ProxyMode, true},
		{"listen.http", c.Listen.HTTP, "127.0.0.1:8080"},
		{"listen.client_ip_header", c.Listen.ClientIPHeader, "X-Forwarded-For"},
		{"limits.max_files", c.Limits.MaxFiles, 10},
		{"limits.max_version_bytes", c.Limits.MaxVersionBytes, units.GiB},
		{"lifecycle.default_grace", c.Lifecycle.DefaultGrace, units.Duration(7 * 24 * time.Hour)},
		{"lifecycle.keep_versions", c.Lifecycle.KeepVersions, 0},
		{"serve.reserved_slugs", c.Serve.ReservedSlugs, []string{"api", "mcp", "admin"}},
		{"serve.compression_cache", c.Serve.CompressionCache, units.Memory{Share: 250}},
		{"tls.dns.api_token", c.TLS.DNS.APIToken, "dns"},
		{"auth.admin_token", c.Auth.AdminToken, testAdminToken},
		{"external_port", c.ExternalPort, 8080},
		{"auth.tokens", c.Auth.Tokens, Tokens{AccessTTL: units.Duration(30 * time.Minute), RefreshTTL: units.Duration(180 * 24 * time.Hour),
			MaxKeyTTL: units.Duration(365 * 24 * time.Hour)}},
	}
	for _, ch := range checks {
		if diff := cmp.Diff(ch.want, ch.got); diff != "" {
			t.Errorf("%s mismatch (-want +got):\n%s", ch.name, diff)
		}
	}
	if c.Auth.OIDC == nil {
		t.Fatal("OIDC not materialised")
	}
	want := OIDC{Issuer: "https://accounts.google.com", ClientID: "cid", ClientSecret: "csecret", AutoProvision: true}
	if diff := cmp.Diff(want, *c.Auth.OIDC); diff != "" {
		t.Errorf("OIDC mismatch (-want +got):\n%s", diff)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	path := writeYAML(t, "base_domain: from.file\ndata_dir: /d\ntls:\n  mode: self-signed\n")
	c, err := LoadWith(path, env(map[string]string{"KAZARI_BASE_DOMAIN": "from.env"}))
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if c.BaseDomain != "from.env" {
		t.Errorf("BaseDomain = %q, want from.env", c.BaseDomain)
	}
	if c.Auth.OIDC != nil {
		t.Errorf("OIDC = %+v, want nil without any KAZARI_AUTH_OIDC_* variable", c.Auth.OIDC)
	}
}

func TestEnvBadValues(t *testing.T) {
	tests := []struct{ key, value string }{
		{"KAZARI_LISTEN_PROXY_MODE", "maybe"},
		{"KAZARI_LIMITS_MAX_FILES", "many"},
		{"KAZARI_LIMITS_MAX_FILE_BYTES", "5 parsecs"},
		{"KAZARI_LIFECYCLE_RETENTION", "soon"},
		{"KAZARI_SERVE_COMPRESSION_CACHE", "lots"},
		{"KAZARI_SERVE_COMPRESSION_CACHE", "-5%"},
		{"KAZARI_AUTH_OIDC_AUTO_PROVISION", "yes please"},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			_, err := LoadWith("", env(map[string]string{tt.key: tt.value}))
			if err == nil || !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("err = %v, want one naming %s", err, tt.key)
			}
		})
	}
}

func TestEnvNamesUnique(t *testing.T) {
	seen := map[string]bool{}
	var walk func(reflect.Type, string)
	walk = func(rt reflect.Type, prefix string) {
		for f := range rt.Fields() {
			name := keyName(f)
			if name == "" {
				continue
			}
			key := prefix + "_" + strings.ToUpper(name)
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				walk(ft, key)
				continue
			}
			if seen[key] {
				t.Errorf("duplicate environment variable %s", key)
			}
			seen[key] = true
		}
	}
	walk(reflect.TypeFor[Config](), envPrefix)
	for _, k := range []string{"KAZARI_TLS_DNS_API_TOKEN", "KAZARI_TLS_DNS_PROVIDER", "KAZARI_AUTH_OIDC_CLIENT_SECRET"} {
		if !seen[k] {
			t.Errorf("missing %s", k)
		}
	}
}

func TestLoadCompressionCache(t *testing.T) {
	for in, want := range map[string]units.Memory{"8%": {Share: 800}, "128MiB": {Size: 128 * units.MiB}, "0": {}} {
		c := Default()
		if err := yaml.Unmarshal([]byte("compression_cache: "+in), &c.Serve); err != nil {
			t.Errorf("yaml compression_cache: %s: %v", in, err)
			continue
		}
		if c.Serve.CompressionCache != want {
			t.Errorf("yaml compression_cache: %s = %+v, want %+v", in, c.Serve.CompressionCache, want)
		}
	}
}

func TestCompressionCacheBytes(t *testing.T) {
	tests := []struct {
		name   string
		set    units.Memory
		limit  int64
		source string
		want   int64
		basis  string
	}{
		{"default in a container", units.Memory{Share: 500}, int64(units.GiB), "cgroup limit", int64(units.GiB) / 20, "5% of 1 GiB cgroup limit"},
		{"capped on a large host", units.Memory{Share: 500}, 64 * int64(units.GiB), "physical memory", int64(units.GiB), "5% of 64 GiB physical memory, capped at 1 GiB"},
		{"unknown memory", units.Memory{Share: 500}, 0, "", int64(64 * units.MiB), "the memory limit is unknown"},
		{"size", units.Memory{Size: 200 * units.MiB}, int64(units.GiB), "cgroup limit", int64(200 * units.MiB), "serve.compression_cache"},
		{"size over the cap", units.Memory{Size: 2 * units.GiB}, 64 * int64(units.GiB), "physical memory", int64(2 * units.GiB), "serve.compression_cache"},
		{"off", units.Memory{}, int64(units.GiB), "cgroup limit", 0, "off"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, basis := Serve{CompressionCache: tt.set}.CompressionCacheBytes(tt.limit, tt.source)
			if n != tt.want || basis != tt.basis {
				t.Errorf("CompressionCacheBytes(%v, %d, %q) = %d, %q; want %d, %q", tt.set, tt.limit, tt.source, n, basis, tt.want, tt.basis)
			}
		})
	}
}

func TestValidateErrors(t *testing.T) {
	oidc := func(c *Config) *OIDC {
		c.Auth.OIDC = &OIDC{Issuer: "https://accounts.google.com", ClientID: "id", ClientSecret: "s", AutoProvision: true}
		return c.Auth.OIDC
	}
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"no base domain", func(c *Config) { c.BaseDomain = "" }, "base_domain: required"},
		{"base domain scheme", func(c *Config) { c.BaseDomain = "https://art.kazari.test" }, "base_domain: must not include a scheme"},
		{"base domain port", func(c *Config) { c.BaseDomain = "localhost:8080" }, "base_domain: must not include a port"},
		{"base domain dot", func(c *Config) { c.BaseDomain = "art.kazari.test." }, "base_domain: must not end with a dot"},
		{"base domain case", func(c *Config) { c.BaseDomain = "Art.example.com" }, "base_domain: must be lower-case"},
		{"base domain chars", func(c *Config) { c.BaseDomain = "art..example.com" }, "base_domain: must be a host name"},
		{"no data dir", func(c *Config) { c.DataDir = "" }, "data_dir: required"},
		{"external scheme", func(c *Config) { c.ExternalScheme = "ftp" }, "external_scheme: must be one of http, https"},
		{"external port", func(c *Config) { c.ExternalPort = 70000 }, "external_port:"},
		{"no https listener", func(c *Config) { c.Listen.HTTPS = "" }, "listen.https: required"},
		{"proxy without http", func(c *Config) { c.Listen.ProxyMode = true; c.Listen.HTTP = "" }, "listen.http: required"},
		{"client ip header", func(c *Config) { c.Listen.ClientIPHeader = "Forwarded" },
			"listen.client_ip_header: must be one of X-Forwarded-For, X-Real-IP"},
		{"empty client ip header", func(c *Config) { c.Listen.ClientIPHeader = "" },
			"listen.client_ip_header: must be one of X-Forwarded-For, X-Real-IP"},
		{"tls mode", func(c *Config) { c.TLS.Mode = "magic" }, "tls.mode: must be one of acme, files, self-signed"},
		{"placeholder base domain", func(c *Config) { c.BaseDomain = "art.example.com" }, "base_domain: art.example.com is the example placeholder"},
		{"placeholder apex", func(c *Config) { c.BaseDomain = "example.org" }, "base_domain: example.org is the example placeholder"},
		{"placeholder email", func(c *Config) { c.TLS.Email = "ops@example.net" }, "tls.email: ops@example.net is the example placeholder"},
		{"email without at", func(c *Config) { c.TLS.Email = "ops" }, "tls.email: must be an email address"},
		{"bare port", func(c *Config) { c.Listen.HTTP = "8080" }, `listen.http: "8080" is not host:port; write 127.0.0.1:8080`},
		{"bare https port", func(c *Config) { c.Listen.HTTPS = "443" }, `listen.https: "443" is not host:port; write 127.0.0.1:443`},
		{"admin listen no port", func(c *Config) { c.Admin.Listen = "localhost" }, `admin.listen: "localhost" is not host:port`},
		{"acme ca", func(c *Config) { c.TLS.CA = "http://ca.example/dir" }, "tls.ca:"},
		{"dns provider", func(c *Config) { c.TLS.DNSProvider = "bind" }, "tls.dns_provider: must be one of"},
		{"dns token", func(c *Config) { c.TLS.DNS.APIToken = "" }, "tls.dns.api_token: required for dns_provider cloudflare (or set KAZARI_TLS_DNS_API_TOKEN)"},
		{"namecheap user", func(c *Config) { c.TLS.DNSProvider = "namecheap" }, "tls.dns.user: required for dns_provider namecheap (or set KAZARI_TLS_DNS_USER)"},
		{"rfc2136 endpoint", func(c *Config) { c.TLS.DNSProvider = "rfc2136"; c.TLS.DNS.APIToken = "k:c2VjcmV0" }, "tls.dns.endpoint: required for dns_provider rfc2136 (or set KAZARI_TLS_DNS_ENDPOINT)"},
		{"rfc2136 key", func(c *Config) { c.TLS.DNSProvider = "rfc2136"; c.TLS.DNS.Endpoint = "ns1.example.net" }, "tls.dns.api_token: must be [ALGORITHM:]KEY_NAME:SECRET"},
		{"rfc2136 every missing key", func(c *Config) { c.TLS.DNSProvider = "rfc2136"; c.TLS.DNS.APIToken = "" },
			"tls.dns.api_token: required for dns_provider rfc2136 (or set KAZARI_TLS_DNS_API_TOKEN)\ntls.dns.endpoint: required for dns_provider rfc2136 (or set KAZARI_TLS_DNS_ENDPOINT)"},
		{"namecheap every missing key", func(c *Config) { c.TLS.DNSProvider = "namecheap"; c.TLS.DNS.APIToken = "" },
			"tls.dns.api_token: required for dns_provider namecheap (or set KAZARI_TLS_DNS_API_TOKEN)\ntls.dns.user: required for dns_provider namecheap (or set KAZARI_TLS_DNS_USER)"},
		{"porkbun key pair", func(c *Config) { c.TLS.DNSProvider = "porkbun" }, "tls.dns.api_token: must be API_KEY:SECRET_API_KEY"},
		{"self without listen.dns", func(c *Config) { c.TLS.DNSProvider = "self"; c.Listen.DNS = "" }, "listen.dns: required"},
		{"self bare port", func(c *Config) { c.TLS.DNSProvider = "self"; c.Listen.DNS = "53" }, `listen.dns: "53" is not host:port; write 127.0.0.1:53`},
		{"cert file", func(c *Config) { c.TLS.Mode = "files"; c.TLS.KeyFile = "k" }, "tls.cert_file: required"},
		{"key file", func(c *Config) { c.TLS.Mode = "files"; c.TLS.CertFile = "c" }, "tls.key_file: required"},
		{"limit zero", func(c *Config) { c.Limits.MaxFiles = 0 }, "limits.max_files: must be greater than 0"},
		{"limit negative", func(c *Config) { c.Limits.UploadTTL = -1 }, "limits.upload_ttl: must be greater than 0"},
		{"file over version", func(c *Config) { c.Limits.MaxFileBytes = 100 * units.MiB }, "limits.max_file_bytes: must not exceed"},
		{"chunk over version", func(c *Config) { c.Limits.MaxChunkBytes = 100 * units.MiB }, "limits.max_chunk_bytes: must not exceed"},
		{"lifecycle zero", func(c *Config) { c.Lifecycle.GCInterval = 0 }, "lifecycle.gc_interval: must be greater than 0"},
		{"keep versions negative", func(c *Config) { c.Lifecycle.KeepVersions = -1 }, "lifecycle.keep_versions: must be a whole number from 0"},
		{"keep versions past the most", func(c *Config) { c.Lifecycle.KeepVersions = artifact.MaxKeepVersions + 1 },
			"lifecycle.keep_versions: must be a whole number from 0"},
		{"reserved slug case", func(c *Config) { c.Serve.ReservedSlugs = []string{"API"} }, "serve.reserved_slugs:"},
		{"default visibility", func(c *Config) { c.Serve.DefaultVisibility = "secret" }, "serve.default_visibility: must be one of public, unlisted, members, private"},
		{"share link lifetime", func(c *Config) { c.Serve.ShareLinkMaxTTL = 0 }, "serve.share_link_max_ttl: must be greater than 0"},
		{"compression cache over half", func(c *Config) { c.Serve.CompressionCache = units.Memory{Share: 5001} },
			"serve.compression_cache: must be a size, 0 to turn compression off, or a percentage above 0% and at most 50%"},
		{"requests per minute", func(c *Config) { c.Serve.RequestsPerMinute = -1 }, "serve.requests_per_minute: must be 0, for no limit, or greater"},
		{"compression cache negative", func(c *Config) { c.Serve.CompressionCache = units.Memory{Size: -1} },
			"serve.compression_cache: must be a size"},
		{"analytics retention", func(c *Config) { c.Analytics.Retention = units.Duration(23 * time.Hour) }, "analytics.retention: must be at least 24h"},
		{"audit retention", func(c *Config) { c.Audit.Retention = units.Duration(time.Hour) }, "audit.retention: must be 0, to keep every event, or at least"},
		{"backup max age", func(c *Config) { c.Backup.MaxAge = units.Duration(-time.Hour) }, "backup.max_age: must not be negative; 0 turns the check off"},
		{"write policy", func(c *Config) { c.Auth.WritePolicy = "anyone" }, "auth.write_policy: must be one of shared, owner"},
		{"access ttl", func(c *Config) { c.Auth.Tokens.AccessTTL = 0 }, "auth.tokens.access_ttl: must be greater than 0"},
		{"refresh ttl", func(c *Config) { c.Auth.Tokens.RefreshTTL = units.Duration(time.Minute) }, "auth.tokens.refresh_ttl: must not be shorter than auth.tokens.access_ttl"},
		{"reuse window negative", func(c *Config) { c.Auth.Tokens.RefreshReuseWindow = -1 }, "auth.tokens.refresh_reuse_window: must not be negative"},
		{"reuse window long", func(c *Config) { c.Auth.Tokens.RefreshReuseWindow = units.Duration(time.Hour) }, "auth.tokens.refresh_reuse_window: must not exceed 5m"},
		{"max key ttl", func(c *Config) { c.Auth.Tokens.MaxKeyTTL = -1 }, "auth.tokens.max_key_ttl: must not be negative"},
		{"oidc issuer", func(c *Config) { oidc(c).Issuer = "http://idp.example" }, "auth.oidc.issuer: must be an https URL"},
		{"oidc client id", func(c *Config) { oidc(c).ClientID = "" }, "auth.oidc.client_id: required"},
		{"oidc client secret", func(c *Config) { oidc(c).ClientSecret = "" }, "auth.oidc.client_secret: required"},
		{"oidc check interval", func(c *Config) { oidc(c).CheckInterval = units.Duration(59 * time.Minute) }, "auth.oidc.check_interval: must be 0 (off) or at least 1h"},
		{"oidc token key missing", func(c *Config) { oidc(c).CheckInterval = units.Duration(time.Hour) }, "auth.oidc.token_key: must be at least 32 characters when check_interval is set"},
		{"oidc token key short", func(c *Config) {
			o := oidc(c)
			o.CheckInterval, o.TokenKey = units.Duration(time.Hour), strings.Repeat("k", 31)
		}, "auth.oidc.token_key: must be at least 32 characters when check_interval is set"},
		{"log level", func(c *Config) { c.Log.Level = "loud" }, "log.level: must be one of debug, info, warn, error"},
		{"log format", func(c *Config) { c.Log.Format = "xml" }, "log.format: must be one of text, json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.mutate(&c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tt.want)
			}
		})
	}
}

func TestValidateCollectsAll(t *testing.T) {
	c := Default()
	c.Log.Level = "loud"
	err := c.Validate()
	if err == nil {
		t.Fatal("want error")
	}
	for _, key := range []string{"base_domain:", "tls.dns.api_token:", "log.level:"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error does not mention %s:\n%v", key, err)
		}
	}
}

func TestRedacted(t *testing.T) {
	c := valid()
	c.Auth.OIDC = &OIDC{Issuer: "https://accounts.google.com", ClientID: "id", ClientSecret: "csecret", AllowedDomains: []string{"example.com"},
		TokenKey: "token-key-secret"}
	m := c.Redacted()

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	for _, secret := range []string{"admin-secret", "dns-secret", "csecret", "token-key-secret"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("redacted output contains %q: %s", secret, data)
		}
	}

	section := func(m map[string]any, key string) map[string]any {
		t.Helper()
		s, ok := m[key].(map[string]any)
		if !ok {
			t.Fatalf("%s is %T, want map", key, m[key])
		}
		return s
	}
	auth := section(m, "auth")
	tls := section(m, "tls")
	checks := []struct {
		name      string
		got, want any
	}{
		{"auth.admin_token", auth["admin_token"], "***"},
		{"tls.dns.api_token", section(tls, "dns")["api_token"], "***"},
		{"auth.oidc.client_secret", section(auth, "oidc")["client_secret"], "***"},
		{"auth.oidc.token_key", section(auth, "oidc")["token_key"], "***"},
		{"auth.oidc.client_id", section(auth, "oidc")["client_id"], "id"},
		{"base_domain", m["base_domain"], "art.kazari.test"},
		{"limits.max_version_bytes", section(m, "limits")["max_version_bytes"], "50MiB"},
		{"lifecycle.default_grace", section(m, "lifecycle")["default_grace"], "336h"},
		{"limits.max_files", section(m, "limits")["max_files"], 2000},
		{"listen.proxy_mode", section(m, "listen")["proxy_mode"], false},
	}
	for _, ch := range checks {
		if diff := cmp.Diff(ch.want, ch.got); diff != "" {
			t.Errorf("%s mismatch (-want +got):\n%s", ch.name, diff)
		}
	}

	d := Default()
	m = d.Redacted()
	if got := section(m, "auth")["admin_token"]; got != "" {
		t.Errorf("empty admin_token = %#v, want empty", got)
	}
	if got, ok := section(m, "auth")["oidc"]; !ok || got != nil {
		t.Errorf("oidc = %#v, want nil", got)
	}
}

func TestPathsAndURLs(t *testing.T) {
	c := valid()
	c.DataDir = "/data"
	checks := []struct{ name, got, want string }{
		{"DBPath", c.DBPath(), "/data/kazari.db"},
		{"BlobDir", c.BlobDir(), "/data/blobs"},
		{"UploadDir", c.UploadDir(), "/data/uploads"},
		{"CertStorageDir", c.CertStorageDir(), "/data/certmagic"},
		{"Host", c.Host("demo"), "demo.art.kazari.test"},
		{"Host empty", c.Host(""), "art.kazari.test"},
		{"ExternalURL", c.ExternalURL("mcp"), "https://mcp.art.kazari.test/"},
	}
	dev := c
	dev.BaseDomain = "localhost"
	dev.ExternalScheme = "http"
	dev.ExternalPort = 8080
	checks = append(checks, struct{ name, got, want string }{"ExternalURL dev", dev.ExternalURL("demo"), "http://demo.localhost:8080/"})
	std := c
	std.ExternalPort = 443
	checks = append(checks, struct{ name, got, want string }{"ExternalURL default port", std.ExternalURL("demo"), "https://demo.art.kazari.test/"})
	for _, ch := range checks {
		if ch.got != ch.want {
			t.Errorf("%s = %q, want %q", ch.name, ch.got, ch.want)
		}
	}
}

func TestLogger(t *testing.T) {
	tests := []struct {
		level, format string
		want          slog.Level
	}{
		{"debug", "text", slog.LevelDebug},
		{"info", "json", slog.LevelInfo},
		{"warn", "text", slog.LevelWarn},
		{"error", "json", slog.LevelError},
	}
	for _, tt := range tests {
		c := valid()
		c.Log.Level, c.Log.Format = tt.level, tt.format
		if got := c.SlogLevel(); got != tt.want {
			t.Errorf("SlogLevel(%s) = %v, want %v", tt.level, got, tt.want)
		}
		var buf bytes.Buffer
		l := c.Logger(&buf, false)
		l.Debug("hidden-unless-debug")
		l.Error("shown")
		out := buf.String()
		if strings.Contains(out, "hidden-unless-debug") != (tt.level == "debug") {
			t.Errorf("level %s: debug line visibility wrong: %q", tt.level, out)
		}
		if strings.HasPrefix(out, "{") != (tt.format == "json") {
			t.Errorf("format %s: output %q", tt.format, out)
		}
	}
}

func TestLoggerJournal(t *testing.T) {
	c := valid()
	c.Log.Level, c.Log.Format = "debug", "json"
	var buf bytes.Buffer
	l := c.Logger(&buf, true).With("component", "test")
	l.Debug("d")
	l.Info("i")
	l.WithGroup("g").Warn("w", "k", "v")
	l.Error("e")

	var got []string
	for line := range strings.Lines(buf.String()) {
		prefix, rest, _ := strings.Cut(line, "{")
		var rec struct{ Msg, Component string }
		if err := json.Unmarshal([]byte("{"+rest), &rec); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		got = append(got, prefix+rec.Msg+" "+rec.Component)
	}
	want := []string{"<7>d test", "<6>i test", "<4>w test", "<3>e test"}
	if !slices.Equal(got, want) {
		t.Errorf("lines = %q, want %q", got, want)
	}
	if !strings.Contains(buf.String(), `"g":{"k":"v"}`) {
		t.Errorf("group lost: %s", buf.String())
	}
}

func TestAdminTokenLength(t *testing.T) {
	tests := []struct {
		base, token string
		ok          bool
	}{
		{"art.kazari.test", "change-me", false},
		{"art.kazari.test", testAdminToken[:MinAdminTokenLen-1], false},
		{"art.kazari.test", testAdminToken, true},
		{"art.kazari.test", "", true},
		{"localhost", "dev-admin-token", true},
		{"dev.localhost", "dev-admin-token", true},
		{"localhost.kazari.test", "dev-admin-token", false},
	}
	for _, tt := range tests {
		c := valid()
		c.BaseDomain, c.Auth.AdminToken = tt.base, tt.token
		err := c.Validate()
		if tt.ok != (err == nil) {
			t.Errorf("base %s, token %q: Validate = %v, want ok %v", tt.base, tt.token, err, tt.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "auth.admin_token: must be at least 32 characters") {
			t.Errorf("base %s, token %q: error %q does not name auth.admin_token", tt.base, tt.token, err)
		}
	}
}

func TestLocalAccounts(t *testing.T) {
	on, off := true, false
	oidc := &OIDC{Issuer: "https://idp.example.com", ClientID: "id", ClientSecret: "secret"}
	tests := []struct {
		name    string
		enabled *bool
		oidc    *OIDC
		want    bool
		invalid bool
	}{
		{name: "default without a provider", want: true},
		{name: "default with a provider", oidc: oidc},
		{name: "off without a provider", enabled: &off},
		{name: "off with a provider", enabled: &off, oidc: oidc},
		{name: "on without a provider", enabled: &on, want: true},
		{name: "on with a provider", enabled: &on, oidc: oidc, want: true, invalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			c.Auth.Local.Enabled, c.Auth.OIDC = tt.enabled, tt.oidc
			if got := c.LocalAccounts(); got != tt.want {
				t.Errorf("LocalAccounts() = %v, want %v", got, tt.want)
			}
			err := c.Validate()
			if tt.invalid != (err != nil && strings.Contains(err.Error(), "auth.local.enabled")) {
				t.Errorf("Validate() = %v, want an auth.local.enabled error: %v", err, tt.invalid)
			}
		})
	}
}

func TestLocalAccountsEnv(t *testing.T) {
	env := map[string]string{"KAZARI_BASE_DOMAIN": "art.kazari.test", "KAZARI_DATA_DIR": t.TempDir(),
		"KAZARI_LISTEN_PROXY_MODE": "true", "KAZARI_AUTH_LOCAL_ENABLED": "false", "KAZARI_AUTH_LOCAL_INVITE_TTL": "3d"}
	c, err := LoadWith("", EnvLookup(env))
	if err != nil {
		t.Fatal(err)
	}
	if c.LocalAccounts() || c.Auth.Local.InviteTTL != units.Duration(3*day) || c.Auth.Local.MinPasswordLength != 15 {
		t.Errorf("auth.local = %+v, LocalAccounts() = %v", c.Auth.Local, c.LocalAccounts())
	}
}

func TestLocalAuthBounds(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"auth.local.min_password_length": func(c *Config) { c.Auth.Local.MinPasswordLength = 7 },
		"auth.local.invite_ttl":          func(c *Config) { c.Auth.Local.InviteTTL = 0 },
		"auth.local.reset_ttl":           func(c *Config) { c.Auth.Local.ResetTTL = -1 },
	} {
		c := valid()
		mutate(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("Validate() = %v, want an error about %s", err, name)
		}
	}
}

func TestAdminURL(t *testing.T) {
	tests := []struct {
		name, listen, url, want string
		dashboard               bool
	}{
		{name: "default", want: "https://admin.art.kazari.test", dashboard: true},
		{name: "private listener without an address", listen: "127.0.0.1:9443"},
		{name: "private listener through a tunnel", listen: "127.0.0.1:9443", url: "http://localhost:9443/", want: "http://localhost:9443", dashboard: true},
		{name: "another name", url: "https://kazari-admin.vpn.example.com", want: "https://kazari-admin.vpn.example.com", dashboard: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			c.Admin.Listen, c.Admin.PublicURL = tt.listen, tt.url
			if err := c.Validate(); err != nil {
				t.Fatal(err)
			}
			if got := c.AdminURL(); got != tt.want {
				t.Errorf("AdminURL() = %q, want %q", got, tt.want)
			}
			if got := c.DashboardEnabled(); got != tt.dashboard {
				t.Errorf("DashboardEnabled() = %v, want %v", got, tt.dashboard)
			}
			c.Admin.Dashboard = false
			if c.DashboardEnabled() {
				t.Error("DashboardEnabled() with admin.dashboard off")
			}
		})
	}
}

func TestCheckAdminURL(t *testing.T) {
	for _, ok := range []string{"https://admin.example.com", "https://admin.example.com:8443/", "http://localhost:9443",
		"http://admin.localhost:8080", "http://127.0.0.1:9443", "http://[::1]:9443"} {
		if err := CheckAdminURL(ok); err != nil {
			t.Errorf("CheckAdminURL(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"admin.example.com", "ftp://admin.example.com", "http://admin.example.com", "http://10.0.0.5:9443",
		"https://admin.example.com/dashboard", "https://admin.example.com/?x=1", "https://user@admin.example.com", "https://"} {
		if err := CheckAdminURL(bad); err == nil {
			t.Errorf("CheckAdminURL(%q) = nil", bad)
		}
		c := valid()
		c.Admin.PublicURL = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "admin.public_url") {
			t.Errorf("Validate() with admin.public_url %q = %v", bad, err)
		}
	}
}

// KAZARI_ADMIN_URL is the command line's and must not move the server's setting.
func TestAdminPublicURLEnv(t *testing.T) {
	base := map[string]string{"KAZARI_BASE_DOMAIN": "art.kazari.test", "KAZARI_DATA_DIR": t.TempDir(), "KAZARI_LISTEN_PROXY_MODE": "true"}
	withEnv := func(k, v string) Config {
		t.Helper()
		m := map[string]string{k: v}
		maps.Copy(m, base)
		c, err := LoadWith("", EnvLookup(m))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := withEnv("KAZARI_ADMIN_PUBLIC_URL", "http://localhost:9443"); c.Admin.PublicURL != "http://localhost:9443" || c.AdminURL() != "http://localhost:9443" {
		t.Errorf("KAZARI_ADMIN_PUBLIC_URL: admin.public_url = %q", c.Admin.PublicURL)
	}
	if c := withEnv("KAZARI_ADMIN_URL", "http://127.0.0.1:1"); c.Admin.PublicURL != "" || c.AdminURL() != "https://admin.art.kazari.test" {
		t.Errorf("KAZARI_ADMIN_URL moved admin.public_url to %q", c.Admin.PublicURL)
	}
	path := writeYAML(t, "base_domain: art.kazari.test\ndata_dir: /srv/k\nadmin:\n  url: http://localhost:9443\n")
	if _, err := LoadWith(path, env(nil)); err == nil || !strings.Contains(err.Error(), "admin.url") {
		t.Errorf("the key admin.url: err = %v, want it refused as unknown", err)
	}
}

func TestDashboardOffOnPlainHTTP(t *testing.T) {
	c := valid()
	c.ExternalScheme = "http"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.AdminURL() != "http://admin.art.kazari.test" || c.DashboardEnabled() {
		t.Errorf("AdminURL() = %q, DashboardEnabled() = %v; want the dashboard off at a plain-http address that is not loopback",
			c.AdminURL(), c.DashboardEnabled())
	}
	c.BaseDomain = "localhost"
	if !c.DashboardEnabled() {
		t.Error("DashboardEnabled() = false at http://admin.localhost")
	}
}

func TestRedactedShowsEffectiveLocalAccounts(t *testing.T) {
	enabled := func(c Config) any {
		return c.Redacted()["auth"].(map[string]any)["local"].(map[string]any)["enabled"]
	}
	c := valid()
	if got := enabled(c); got != true {
		t.Errorf("auth.local.enabled without a provider = %v, want true", got)
	}
	c.Auth.OIDC = &OIDC{Issuer: "https://idp.example.com", ClientID: "id", ClientSecret: "secret"}
	if got := enabled(c); got != false {
		t.Errorf("auth.local.enabled with a provider = %v, want false", got)
	}
}

func TestLoadDataMatchesLoadWith(t *testing.T) {
	const path = "../../deploy/kazari.yaml"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", path, err)
	}
	lookup := env(map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "tok", "KAZARI_BASE_DOMAIN": "art.kazari.test"})
	want, err := LoadWith(path, lookup)
	if err != nil {
		t.Fatalf("LoadWith(%q): %v", path, err)
	}
	got, err := LoadData(data, path, lookup)
	if err != nil {
		t.Fatalf("LoadData(%q): %v", path, err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("LoadData(%q) differs from LoadWith (-want +got):\n%s", path, diff)
	}
	if _, err := LoadData([]byte("base_domain: [\n"), "broken.yaml", lookup); err == nil || !strings.Contains(err.Error(), "broken.yaml") {
		t.Errorf("LoadData(broken.yaml) = %v, want an error naming broken.yaml", err)
	}
}

func TestParseEnvMatchesLoadEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kazari.env")
	data := []byte("A=1\nexport B='two words'\n# C=3\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
	want, err := LoadEnvFile(path)
	if err != nil {
		t.Fatalf("LoadEnvFile(%q): %v", path, err)
	}
	got, err := ParseEnv(data, path)
	if err != nil {
		t.Fatalf("ParseEnv(%q): %v", data, err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ParseEnv(%q) differs from LoadEnvFile (-want +got):\n%s", data, diff)
	}
}
