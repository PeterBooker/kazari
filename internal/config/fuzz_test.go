package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/config"
)

func FuzzLoadFile(f *testing.F) {
	for _, s := range []string{
		"base_domain: art.kazari.test\ntls:\n  mode: self-signed\n",
		"limits:\n  max_files: lots\n  max_version_bytes: 50 megs\n",
		"auth:\n  oidc:\n    client_id: x\n",
		"base_domain: art.kazari.test\ntls:\n  dns_provider: rfc2136\n  dns:\n    endpoint: ns1.example.net:53\n    api_token: hmac-sha256:kazari:c2VjcmV0\n",
		"base_domain: art.kazari.test\ntls:\n  dns_provider: porkbun\n  dns:\n    api_token: pk1_a\n",
		"auth: on\n", "listen: &l\n  https: \":443\"\nadmin:\n  <<: *l\n", "a: [b, {c: d}]\n", "- 1\n- 2\n", "base_domian: x\n", "",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, doc string) {
		path := filepath.Join(t.TempDir(), "kazari.yaml")
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadWith(path, func(string) (string, bool) { return "", false })
		if err != nil {
			if !strings.HasPrefix(err.Error(), "config: ") {
				t.Errorf("LoadWith(%q) error %q does not start with config:", doc, err)
			}
			return
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("LoadWith(%q) returned a configuration that does not validate: %v", doc, err)
		}
	})
}

func FuzzExpand(f *testing.F) {
	for _, s := range []string{"${TOKEN}", "${EMPTY}", "${TOKEN:-dflt}", "${MISSING:-dflt}", "${EMPTY:-dflt}", "${MISSING:-}",
		"${MISSING:-http://x:1/a?b=c$d{e # f}", "${MISSING:-127.0.0.1}:${PORT}", "$$5 and $${TOKEN}", "$TOKEN $ ${TOKEN}$",
		"${MISSING:-$${TOKEN}}", "plain text", "${MISSING}", "${1BAD}", "${TOKEN", "${}", "$", "$$$", ""} {
		f.Add(s, "s3cret")
	}
	f.Add("${TOKEN}", "$${TOKEN} ${TOKEN:-x} $$")
	f.Fuzz(func(t *testing.T, s, value string) {
		vars := func(name string) (string, bool) {
			switch name {
			case "TOKEN":
				return value, true
			case "EMPTY":
				return "", true
			}
			return "", false
		}
		got, errs := config.Expand(s, vars)
		if !strings.Contains(s, "${") {
			if want := strings.ReplaceAll(s, "$$", "$"); got != want || len(errs) > 0 {
				t.Errorf("Expand(%q) = %q, %v, want %q", s, got, errs, want)
			}
		}

		escaped := strings.ReplaceAll(s, "$", "$$")
		for in, want := range map[string]string{
			escaped:                          s,
			escaped + "${TOKEN}" + escaped:   s + value + s,
			"${EMPTY:-}${TOKEN:-}" + escaped: value + s,
		} {
			if got, errs := config.Expand(in, vars); got != want || len(errs) > 0 {
				t.Errorf("Expand(%q) with TOKEN=%q = %q, %v, want %q", in, value, got, errs, want)
			}
		}
		if !strings.Contains(s, "}") {
			in := "${MISSING:-" + s + "}"
			if got, errs := config.Expand(in, vars); got != s || len(errs) > 0 {
				t.Errorf("Expand(%q) = %q, %v, want the default", in, got, errs)
			}
		}
	})
}
