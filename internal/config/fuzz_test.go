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

func FuzzArchived(f *testing.F) {
	for _, s := range []string{
		"base_domain: ${BASE}\ntls:\n  dns:\n    api_token: s3cret\n",
		"telemetry:\n  otlp:\n    headers:\n      authorization: Bearer ${T}\n      x: y\n",
		"a: &x s\nauth:\n  admin_token: *x\n", "auth:\n  oidc:\n    <<: [&o {token_key: k}]\n", "auth: [1]\n", "",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, doc string) {
		dir := t.TempDir()
		path := filepath.Join(dir, "kazari.yaml")
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		file, vars, err := config.Archived(path, config.Origin{})
		if err != nil {
			return
		}
		for _, v := range vars {
			if v == "" || strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_") != "" {
				t.Errorf("Archived(%q) names variable %q", doc, v)
			}
		}
		// Idempotent: the copy holds no secret written in it.
		again := filepath.Join(dir, "again.yaml")
		if err := os.WriteFile(again, file, 0o600); err != nil {
			t.Fatal(err)
		}
		second, _, err := config.Archived(again, config.Origin{})
		if err != nil {
			t.Fatalf("Archived of its own output %q: %v", file, err)
		}
		if string(second) != string(file) {
			t.Errorf("Archived(%q) = %q, and of that %q: want no change", doc, file, second)
		}
	})
}
