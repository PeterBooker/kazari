package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/config"
)

func TestArchived(t *testing.T) {
	tests := []struct {
		name         string
		file         string
		env          map[string]string // key path to the KAZARI_* variable that set it
		wantFile     string
		wantVars     []string
		wantDefaults []string
	}{
		{
			name:         "references",
			file:         "# the instance\nbase_domain: ${BASE}\ntls:\n  dns:\n    api_token: ${KAZARI_TLS_DNS_API_TOKEN}\nlisten:\n  https: ${HTTPS:-:443}\n",
			wantFile:     "base_domain: ${BASE}\ntls:\n    dns:\n        api_token: ${KAZARI_TLS_DNS_API_TOKEN}\nlisten:\n    https: ${HTTPS:-:443}\n",
			wantVars:     []string{"BASE", "KAZARI_TLS_DNS_API_TOKEN"},
			wantDefaults: []string{"HTTPS"},
		},
		{
			name:     "escaped dollar beside a reference",
			file:     "base_domain: art.example.com\nauth:\n  admin_token: $${NOT_A_REFERENCE}x${TOKEN}\n",
			wantFile: "base_domain: art.example.com\nauth:\n    admin_token: \"\"\n",
			wantVars: []string{"KAZARI_AUTH_ADMIN_TOKEN", "TOKEN"},
		},
		{
			name:     "literal secret",
			file:     "base_domain: art.example.com # here\ntls:\n  dns:\n    api_token: s3cret\n",
			wantFile: "base_domain: art.example.com\ntls:\n    dns:\n        api_token: \"\"\n",
			wantVars: []string{"KAZARI_TLS_DNS_API_TOKEN"},
		},
		{
			name:         "secret as a default",
			file:         "auth:\n  admin_token: ${ADMIN_TOKEN:-s3cretdefault}\n",
			wantFile:     "auth:\n    admin_token: \"\"\n",
			wantVars:     []string{"KAZARI_AUTH_ADMIN_TOKEN"},
			wantDefaults: []string{"ADMIN_TOKEN"},
		},
		{
			name:     "secret text before a reference",
			file:     "auth:\n  admin_token: s3cret${SUFFIX}\n",
			wantFile: "auth:\n    admin_token: \"\"\n",
			wantVars: []string{"KAZARI_AUTH_ADMIN_TOKEN", "SUFFIX"},
		},
		{
			name:     "two references",
			file:     "auth:\n  admin_token: ${A}${B}\n",
			wantFile: "auth:\n    admin_token: \"\"\n",
			wantVars: []string{"A", "B", "KAZARI_AUTH_ADMIN_TOKEN"},
		},
		{
			name:         "one name with and without a default",
			file:         "base_domain: ${BASE}\nexternal_url: https://${BASE:-art.example.com}/\n",
			wantFile:     "base_domain: ${BASE}\nexternal_url: https://${BASE:-art.example.com}/\n",
			wantVars:     []string{"BASE"},
			wantDefaults: nil,
		},
		{
			name:     "old secret commented out",
			file:     "# admin_token: 0ld-s3cret\nauth: # was s3cret\n  admin_token: ${TOKEN} # rotated from s3cret\n  # admin_token: s3cret\n",
			wantFile: "auth:\n    admin_token: ${TOKEN}\n",
			wantVars: []string{"TOKEN"},
		},
		{
			name:     "literal header beside a referenced one",
			file:     "telemetry:\n  otlp:\n    headers:\n      authorization: Bearer ${OTLP}\n      x-key: s3cret\n",
			wantFile: "telemetry:\n    otlp:\n        headers:\n            authorization: \"\"\n            x-key: \"\"\n",
			wantVars: []string{"KAZARI_TELEMETRY_OTLP_HEADERS", "OTLP"},
		},
		{
			name:     "secret through an alias",
			file:     "base_domain: &d s3cret\nauth:\n  admin_token: *d\n",
			wantFile: "base_domain: &d s3cret\nauth:\n    admin_token: \"\"\n",
			wantVars: []string{"KAZARI_AUTH_ADMIN_TOKEN"},
		},
		{
			name:     "secret in a merged mapping",
			file:     "x-oidc: &o\n  token_key: s3cret\nauth:\n  oidc:\n    <<: *o\n    issuer: https://id.example.com\n",
			wantFile: "x-oidc: &o\n    token_key: \"\"\nauth:\n    oidc:\n        !!merge <<: *o\n        issuer: https://id.example.com\n",
			wantVars: []string{"KAZARI_AUTH_OIDC_TOKEN_KEY"},
		},
		{
			name:     "overrides",
			file:     "base_domain: art.example.com\n",
			env:      map[string]string{"auth.oidc.client_secret": "KAZARI_AUTH_OIDC_CLIENT_SECRET_FILE", "listen.https": "KAZARI_LISTEN_HTTPS"},
			wantFile: "base_domain: art.example.com\n",
			wantVars: []string{"KAZARI_AUTH_OIDC_CLIENT_SECRET_FILE", "KAZARI_LISTEN_HTTPS"},
		},
		{
			name:     "comments only",
			file:     "# admin_token: s3cret\n",
			wantFile: "",
		},
		{
			name:     "a lone tag",
			file:     "!\n",
			wantFile: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "kazari.yaml")
			if err := os.WriteFile(path, []byte(tt.file), 0o600); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			origin := config.Origin{File: path, Keys: map[string]config.Source{}}
			for k, env := range tt.env {
				origin.Keys[k] = config.Source{Env: env}
			}
			a, err := config.Archived(path, origin)
			if err != nil {
				t.Fatalf("Archived(%q): %v", tt.file, err)
			}
			if diff := cmp.Diff(tt.wantFile, string(a.File)); diff != "" {
				t.Errorf("Archived(%q) file (-want +got):\n%s", tt.file, diff)
			}
			if a.File == nil {
				t.Errorf("Archived(%q) file = nil, want the file, even empty", tt.file)
			}
			if tt.name != "secret through an alias" && strings.Contains(string(a.File), "s3cret") {
				t.Errorf("Archived(%q) file = %q, which holds the secret", tt.file, a.File)
			}
			if diff := cmp.Diff(tt.wantVars, a.Variables); diff != "" {
				t.Errorf("Archived(%q) variables (-want +got):\n%s", tt.file, diff)
			}
			if diff := cmp.Diff(tt.wantDefaults, a.Defaults); diff != "" {
				t.Errorf("Archived(%q) defaults (-want +got):\n%s", tt.file, diff)
			}
		})
	}
}

func TestArchivedWithoutFile(t *testing.T) {
	origin := config.Origin{Preset: "--local", Keys: map[string]config.Source{"base_domain": {Env: "KAZARI_BASE_DOMAIN"}}}
	a, err := config.Archived("", origin)
	if err != nil || a.File != nil {
		t.Errorf("Archived without a file = %q, %v; want no file", a.File, err)
	}
	if diff := cmp.Diff([]string{"KAZARI_BASE_DOMAIN"}, a.Variables); diff != "" {
		t.Errorf("Archived without a file: variables (-want +got):\n%s", diff)
	}
}

// What the archive holds loads where the variables it names are set.
func TestArchivedLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.yaml")
	doc := "base_domain: ${BASE}\ntls:\n  mode: acme\n  email: ops@kazari.test\n  dns_provider: cloudflare\n  dns:\n    api_token: s3cret\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	a, err := config.Archived(path, config.Origin{})
	if err != nil {
		t.Fatalf("Archived(%q): %v", doc, err)
	}
	restored := filepath.Join(dir, "restored.yaml")
	if err := os.WriteFile(restored, a.File, 0o600); err != nil {
		t.Fatalf("write %s: %v", restored, err)
	}
	env := map[string]string{}
	for _, v := range a.Variables {
		env[v] = "art.kazari.test"
	}
	env["KAZARI_TLS_DNS_API_TOKEN"] = "from the environment"
	cfg, err := config.LoadWith(restored, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatalf("LoadWith(the archived file %q): %v", a.File, err)
	}
	if cfg.TLS.DNS.APIToken != "from the environment" || cfg.BaseDomain != "art.kazari.test" {
		t.Errorf("archived file loaded: token %q, base_domain %q; want the environment's", cfg.TLS.DNS.APIToken, cfg.BaseDomain)
	}
}
