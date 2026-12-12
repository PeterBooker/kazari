package config_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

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
		"auth:\n  admin_token: ${ADMIN_TOKEN:-s3cretdefault}\n", "auth:\n  admin_token: abcsecret${SUFFIX}\n",
		"auth:\n  admin_token: ${A}${B}\n", "# admin_token: 0ld\nauth: # old\n  admin_token: ${T} # was x\n",
		"base_domain: ${B}\nexternal_url: ${B:-x}\nlisten:\n  https: ${H:-:443}\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, doc string) {
		dir := t.TempDir()
		path := filepath.Join(dir, "kazari.yaml")
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		a, err := config.Archived(path, config.Origin{})
		if err != nil {
			return
		}
		for _, v := range slices.Concat(a.Variables, a.Defaults) {
			if v == "" || strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_") != "" {
				t.Errorf("Archived(%q) names variable %q", doc, v)
			}
		}
		for _, v := range a.Defaults {
			if slices.Contains(a.Variables, v) {
				t.Errorf("Archived(%q) names %s both with and without a default", doc, v)
			}
		}
		var copied yaml.Node
		if err := yaml.Unmarshal(a.File, &copied); err != nil {
			t.Fatalf("Archived(%q) = %q, which does not parse: %v", doc, a.File, err)
		}
		if c := comment(&copied, map[*yaml.Node]bool{}); c != "" {
			t.Errorf("Archived(%q) = %q, which keeps the comment %q", doc, a.File, c)
		}
		// The copy holds no secret written in it: a second pass clears none, so it
		// names no variable the first did not. Its text may still differ, where
		// yaml.v3 does not read back what it writes of an odd block scalar.
		again := filepath.Join(dir, "again.yaml")
		if err := os.WriteFile(again, a.File, 0o600); err != nil {
			t.Fatalf("write %s: %v", again, err)
		}
		second, err := config.Archived(again, config.Origin{})
		if err != nil {
			t.Fatalf("Archived of its own output %q: %v", a.File, err)
		}
		for _, v := range second.Variables {
			if !slices.Contains(a.Variables, v) {
				t.Errorf("Archived(%q) = %q, which still holds a secret: a second pass names %s", doc, a.File, v)
			}
		}
	})
}

func comment(n *yaml.Node, seen map[*yaml.Node]bool) string {
	if seen[n] {
		return ""
	}
	seen[n] = true
	if c := n.HeadComment + n.LineComment + n.FootComment; c != "" {
		return c
	}
	for _, c := range n.Content {
		if found := comment(c, seen); found != "" {
			return found
		}
	}
	return ""
}
