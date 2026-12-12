package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/config"
)

func TestArchived(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		env      map[string]string // key path to the KAZARI_* variable that set it
		wantFile string            // "" means the file unchanged
		wantVars []string
	}{
		{
			name:     "references",
			file:     "# the instance\nbase_domain: ${BASE}\ntls:\n  dns:\n    api_token: ${KAZARI_TLS_DNS_API_TOKEN}\nlisten:\n  https: ${HTTPS:-:443}\n",
			wantVars: []string{"BASE", "KAZARI_TLS_DNS_API_TOKEN"},
		},
		{
			name:     "escaped dollar",
			file:     "base_domain: art.example.com\nauth:\n  admin_token: $${NOT_A_REFERENCE}x${TOKEN}\n",
			wantVars: []string{"TOKEN"},
		},
		{
			name:     "literal secret",
			file:     "base_domain: art.example.com # here\ntls:\n  dns:\n    api_token: s3cret\n",
			wantFile: "base_domain: art.example.com # here\ntls:\n    dns:\n        api_token: \"\"\n",
			wantVars: []string{"KAZARI_TLS_DNS_API_TOKEN"},
		},
		{
			name:     "literal header beside a referenced one",
			file:     "telemetry:\n  otlp:\n    headers:\n      authorization: Bearer ${OTLP}\n      x-key: s3cret\n",
			wantFile: "telemetry:\n    otlp:\n        headers:\n            authorization: Bearer ${OTLP}\n            x-key: \"\"\n",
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
			wantVars: []string{"KAZARI_AUTH_OIDC_CLIENT_SECRET_FILE", "KAZARI_LISTEN_HTTPS"},
		},
		{
			name: "comments only",
			file: "# nothing set\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "kazari.yaml")
			if err := os.WriteFile(path, []byte(tt.file), 0o600); err != nil {
				t.Fatal(err)
			}
			origin := config.Origin{File: path, Keys: map[string]config.Source{}}
			for k, env := range tt.env {
				origin.Keys[k] = config.Source{Env: env}
			}
			file, vars, err := config.Archived(path, origin)
			if err != nil {
				t.Fatalf("Archived(%q): %v", tt.file, err)
			}
			want := tt.wantFile
			if want == "" {
				want = tt.file
			}
			if diff := cmp.Diff(want, string(file)); diff != "" {
				t.Errorf("Archived(%q) file (-want +got):\n%s", tt.file, diff)
			}
			if diff := cmp.Diff(tt.wantVars, vars); diff != "" {
				t.Errorf("Archived(%q) variables (-want +got):\n%s", tt.file, diff)
			}
		})
	}
}

func TestArchivedWithoutFile(t *testing.T) {
	origin := config.Origin{Preset: "--local", Keys: map[string]config.Source{"base_domain": {Env: "KAZARI_BASE_DOMAIN"}}}
	file, vars, err := config.Archived("", origin)
	if err != nil || file != nil {
		t.Errorf("Archived without a file = %q, %v; want no file", file, err)
	}
	if diff := cmp.Diff([]string{"KAZARI_BASE_DOMAIN"}, vars); diff != "" {
		t.Errorf("Archived without a file: variables (-want +got):\n%s", diff)
	}
}

// What the archive holds loads where the variables it names are set.
func TestArchivedLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.yaml")
	doc := "base_domain: ${BASE}\ntls:\n  mode: acme\n  email: ops@kazari.test\n  dns_provider: cloudflare\n  dns:\n    api_token: s3cret\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	file, vars, err := config.Archived(path, config.Origin{})
	if err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(dir, "restored.yaml")
	if err := os.WriteFile(restored, file, 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, v := range vars {
		env[v] = "art.kazari.test"
	}
	env["KAZARI_TLS_DNS_API_TOKEN"] = "from the environment"
	cfg, err := config.LoadWith(restored, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatalf("LoadWith(the archived file %q): %v", file, err)
	}
	if cfg.TLS.DNS.APIToken != "from the environment" || cfg.BaseDomain != "art.kazari.test" {
		t.Errorf("archived file loaded: token %q, base_domain %q; want the environment's", cfg.TLS.DNS.APIToken, cfg.BaseDomain)
	}
}
