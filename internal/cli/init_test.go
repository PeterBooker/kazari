package cli_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/deploy"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/config"
)

// initDir is a directory for kazari init to write into, and the paths it writes.
func initDir(t *testing.T) (yml, env string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "etc")
	return filepath.Join(dir, "kazari.yaml"), filepath.Join(dir, "kazari.env")
}

// runInit answers on a terminal when terminal is set, else on none. The KAZARI_*
// variables of the process are cleared: the check init runs after writing reads them.
func runInit(t *testing.T, vars map[string]string, sd *cli.Systemd, stdin string, terminal bool, args ...string) result {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "KAZARI_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
	in := strings.NewReader(stdin)
	e := cli.Env{Stdin: in, LookupEnv: envMap(vars), Systemd: sd}
	if terminal {
		e.IsTerminal = func(stream any) bool { return stream == in }
	}
	return runEnv(t, e, append([]string{"init"}, args...)...)
}

// loadWritten reads what init wrote with nothing but kazari.env around it, as the unit runs it.
func loadWritten(t *testing.T, yml, env string) config.Config {
	t.Helper()
	vars, err := config.LoadEnvFile(env)
	if err != nil {
		t.Fatalf("config.LoadEnvFile(%q) of what init wrote: %v", env, err)
	}
	cfg, err := config.LoadWith(yml, envMap(vars))
	if err != nil {
		t.Fatalf("config.LoadWith(%q) of what init wrote: %v", yml, err)
	}
	return cfg
}

func writeTestFile(t *testing.T, path string, b []byte, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q): %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, b, mode); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", path, err)
	}
	return string(b)
}

func TestInitFromFlags(t *testing.T) {
	yml, env := initDir(t)
	args := []string{"--config", yml, "--base-domain", "art.mysite.dev", "--email", "ops@mysite.dev", "--dns-provider", "cloudflare", "--no-check"}
	r := runInit(t, map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "tok-123"}, nil, "", false, args...)
	if r.code != 0 {
		t.Fatalf("init %v: %+v, want exit 0", args, r)
	}
	cfg := loadWritten(t, yml, env)
	got := []string{cfg.BaseDomain, cfg.TLS.Email, cfg.TLS.DNSProvider, cfg.TLS.DNS.APIToken}
	if diff := cmp.Diff([]string{"art.mysite.dev", "ops@mysite.dev", "cloudflare", "tok-123"}, got); diff != "" {
		t.Errorf("init %v wrote a configuration of (-want +got):\n%s", args, diff)
	}
	for path, mode := range map[string]fs.FileMode{yml: 0o644, env: 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("init %v: Stat(%q) = %v, %v; want mode %v", args, path, info, err, mode)
		}
	}
	if b := readTestFile(t, yml); strings.Contains(b, "tok-123") {
		t.Errorf("init %v wrote the token into %s:\n%s", args, yml, b)
	}
	for _, want := range []string{"wrote " + yml, "wrote " + env + " (mode 0600)", "config       ok", "Start the server: kazari serve --config " + yml, "kazari admin setup-link"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("init %v: stdout lacks %q:\n%s", args, want, r.stdout)
		}
	}
	if r.stderr != "" {
		t.Errorf("init %v without a terminal: stderr = %q, want nothing asked or warned", args, r.stderr)
	}
}

func TestInitKeepsAnswersAsGiven(t *testing.T) {
	yml, env := initDir(t)
	vars := map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "ab$$cd${HOME} #x", "KAZARI_TLS_DNS_USER": "ab$$cd${HOME}"}
	args := []string{"--config", yml, "--base-domain", "art.mysite.dev", "--email", "a$b@mysite.dev", "--dns-provider", "namecheap",
		"--dns", "client_ip=203.0.113.10", "--no-check"}
	r := runInit(t, vars, nil, "", false, args...)
	if r.code != 0 {
		t.Fatalf("init %v with %v: %+v, want exit 0", args, vars, r)
	}
	cfg := loadWritten(t, yml, env)
	got := []string{cfg.TLS.Email, cfg.TLS.DNS.APIToken, cfg.TLS.DNS.User, cfg.TLS.DNS.ClientIP}
	if diff := cmp.Diff([]string{"a$b@mysite.dev", vars["KAZARI_TLS_DNS_API_TOKEN"], vars["KAZARI_TLS_DNS_USER"], "203.0.113.10"}, got); diff != "" {
		t.Errorf("init %v with %v wrote a configuration of (-want +got):\n%s", args, vars, diff)
	}
}

func TestInitDNSFlagKeepsSemicolons(t *testing.T) {
	yml, env := initDir(t)
	args := []string{"--config", yml, "--base-domain", "art.mysite.dev", "--dns-provider", "cloudflare", "--dns", "api_token=ab;user=evil", "--no-check"}
	r := runInit(t, nil, nil, "", false, args...)
	if r.code != 0 {
		t.Fatalf("init %v: %+v, want exit 0", args, r)
	}
	cfg := loadWritten(t, yml, env)
	if got := []string{cfg.TLS.DNS.APIToken, cfg.TLS.DNS.User}; !cmp.Equal(got, []string{"ab;user=evil", ""}) {
		t.Errorf("init %v: api_token, user = %q, want %q", args, got, []string{"ab;user=evil", ""})
	}
}

func TestInitRefusesBeforeWriting(t *testing.T) {
	tests := []struct {
		name string
		vars map[string]string
		args []string
		want string
	}{
		{"no domain", nil, []string{"--dns-provider", "self"}, "base_domain: required; give it with --base-domain"},
		{"placeholder domain", nil, []string{"--base-domain", "art.example.com", "--dns-provider", "self"}, "--base-domain: art.example.com is the example placeholder"},
		{"no provider", nil, []string{"--base-domain", "art.mysite.dev"}, "give it with --dns-provider"},
		{"unknown provider", nil, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "nope"}, "--dns-provider: must be one of"},
		{"no token", nil, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "cloudflare"}, "give it with $KAZARI_TLS_DNS_API_TOKEN or --dns api_token=..."},
		{"no user", map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "k"}, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "namecheap"}, "give it with $KAZARI_TLS_DNS_USER or --dns user=..."},
		{"unknown dns key", nil, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "self", "--dns", "zone=x"}, "--dns zone: not a key of tls.dns; the keys are api_token, "},
		{"token with a quote", map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "it's"}, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "cloudflare"}, "KAZARI_TLS_DNS_API_TOKEN: holds a quote"},
		{"line break in the email", nil, []string{"--base-domain", "art.mysite.dev", "--email", "a@mysite.dev\nx", "--dns-provider", "self"}, "--email: holds a control character"},
		{"line break in a dns key", map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "k"}, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "namecheap", "--dns", "user=ab\ncd"}, "--dns user=...: holds a control character"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			yml, env := initDir(t)
			r := runInit(t, tt.vars, nil, "", false, append([]string{"--config", yml, "--no-check"}, tt.args...)...)
			if r.code != 2 || !strings.Contains(r.stderr, tt.want) {
				t.Errorf("init %v: %+v, want exit 2 naming %q", tt.args, r, tt.want)
			}
			for _, p := range []string{yml, env} {
				if _, err := os.Stat(p); err == nil {
					t.Errorf("init %v wrote %s, want nothing written", tt.args, p)
				}
			}
		})
	}
}

func TestInitChecksTheDirectoryFirst(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory, so this needs a user without root")
	}
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatalf("Chmod(%q): %v", parent, err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	yml := filepath.Join(parent, "etc", "kazari.yaml")
	r := runInit(t, nil, nil, "art.mysite.dev\n\nself\n", true, "--config", yml, "--no-check")
	if r.code != 2 || !strings.Contains(r.stderr, "sudo kazari init") || strings.Contains(r.stderr, "Base domain") {
		t.Errorf("init --config %s under a read-only directory: %+v, want exit 2 naming sudo before any question", yml, r)
	}
}

func TestInitAsks(t *testing.T) {
	yml, env := initDir(t)
	answers := "art.example.com\nart.mysite.dev\n\nnamecheap\nkey with spaces#1\napiuser\n"
	r := runInit(t, nil, nil, answers, true, "--config", yml, "--no-check")
	if r.code != 0 {
		t.Fatalf("init answering %q: %+v, want exit 0", answers, r)
	}
	cfg := loadWritten(t, yml, env)
	got := []string{cfg.BaseDomain, cfg.TLS.Email, cfg.TLS.DNSProvider, cfg.TLS.DNS.APIToken, cfg.TLS.DNS.User}
	if diff := cmp.Diff([]string{"art.mysite.dev", "", "namecheap", "key with spaces#1", "apiuser"}, got); diff != "" {
		t.Errorf("init answering %q wrote a configuration of (-want +got):\n%s", answers, diff)
	}
	for _, want := range []string{"is the example placeholder", "(Enter to leave it empty)", "[cloudflare]", "API token for namecheap", "tls.dns.user for namecheap"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("init answering %q: questions lack %q:\n%s", answers, want, r.stderr)
		}
	}
	for _, optional := range []string{"tls.dns.endpoint", "tls.dns.client_ip"} {
		if strings.Contains(r.stderr, optional) {
			t.Errorf("init answering %q asked for the optional %s:\n%s", answers, optional, r.stderr)
		}
	}
}

func TestInitAsksNothingWithYes(t *testing.T) {
	yml, _ := initDir(t)
	r := runInit(t, nil, nil, "art.mysite.dev\n", true, "--config", yml, "--no-check", "-y")
	if r.code != 2 || !strings.Contains(r.stderr, "give it with --base-domain") {
		t.Errorf("init -y on a terminal: %+v, want exit 2 naming --base-domain", r)
	}
}

func TestInitInputEnds(t *testing.T) {
	yml, _ := initDir(t)
	r := runInit(t, nil, nil, "art.mysite.dev\n", true, "--config", yml, "--no-check")
	if r.code == 0 || !strings.Contains(r.stderr, "the input ended before every question was answered") {
		t.Errorf("init answering only %q: %+v, want a failure saying the input ended", "art.mysite.dev", r)
	}
}

func TestInitSelf(t *testing.T) {
	yml, env := initDir(t)
	r := runInit(t, nil, nil, "art.mysite.dev\n\nself\n", true, "--config", yml, "--no-check")
	if r.code != 0 {
		t.Fatalf("init with self: %+v, want exit 0", r)
	}
	if cfg := loadWritten(t, yml, env); cfg.TLS.DNSProvider != "self" {
		t.Errorf("init with self: tls.dns_provider = %q, want self", cfg.TLS.DNSProvider)
	}
	if b := readTestFile(t, yml); strings.Contains(b, "api_token") || strings.Contains(b, "replace the three lines above") {
		t.Errorf("init with self kept the token's lines in %s:\n%s", yml, b)
	}
	record := "_acme-challenge.art.mysite.dev.  NS  art.mysite.dev."
	if !strings.Contains(r.stderr, record) || !strings.Contains(r.stdout, record) || !strings.Contains(r.stdout, "port 53") {
		t.Errorf("init with self: %+v, want the NS record %q and port 53 named", r, record)
	}
	if strings.Contains(r.stderr, "API token") {
		t.Errorf("init with self asked for a token:\n%s", r.stderr)
	}
}

// TestInitEveryProvider answers every question init asks a provider, so a provider added
// to certs fails here if what init writes for it does not load.
func TestInitEveryProvider(t *testing.T) {
	// A token in the form its provider checks; other providers take any text.
	tokens := map[string]string{
		"route53": "AKIDEXAMPLE:secret",
		"ovh":     "app-key:app-secret:consumer-key",
		"rfc2136": "kazari-key:c2VjcmV0",
		"porkbun": "pk1_key:sk1_secret",
	}
	for _, p := range certs.DNSProviders {
		t.Run(p, func(t *testing.T) {
			yml, env := initDir(t)
			token, ok := tokens[p]
			if !ok {
				token = "answer-1"
			}
			answers := "art.mysite.dev\n\n" + p + "\n" + token + "\n" + strings.Repeat("answer-1\n", 8)
			r := runInit(t, nil, nil, answers, true, "--config", yml, "--no-check")
			if r.code != 0 {
				t.Fatalf("init answering %q: %+v, want exit 0", answers, r)
			}
			if cfg := loadWritten(t, yml, env); cfg.TLS.DNSProvider != p {
				t.Errorf("init answering %q: tls.dns_provider = %q, want %q", answers, cfg.TLS.DNSProvider, p)
			}
		})
	}
}

func TestInitExistingFiles(t *testing.T) {
	args := func(yml string, extra ...string) []string {
		return append([]string{"--config", yml, "--base-domain", "art.mysite.dev", "--dns-provider", "self", "--no-check"}, extra...)
	}

	t.Run("as a package installs them", func(t *testing.T) {
		yml, env := initDir(t)
		writeTestFile(t, yml, deploy.Config, 0o644)
		writeTestFile(t, env, deploy.Env, 0o600)
		if r := runInit(t, nil, nil, "", false, args(yml)...); r.code != 0 {
			t.Fatalf("init %v over the shipped files: %+v, want exit 0", args(yml), r)
		}
		if cfg := loadWritten(t, yml, env); cfg.BaseDomain != "art.mysite.dev" {
			t.Errorf("init %v over the shipped files: base_domain = %q, want art.mysite.dev", args(yml), cfg.BaseDomain)
		}
	})
	t.Run("as init wrote them", func(t *testing.T) {
		yml, env := initDir(t)
		if r := runInit(t, nil, nil, "", false, args(yml)...); r.code != 0 {
			t.Fatalf("init %v: %+v, want exit 0", args(yml), r)
		}
		again := []string{"--config", yml, "--base-domain", "art.mysite.dev", "--dns-provider", "cloudflare", "--dns", "api_token=t$1 x", "--no-check"}
		if r := runInit(t, nil, nil, "", false, again...); r.code != 0 {
			t.Fatalf("init %v over its own files: %+v, want exit 0", again, r)
		}
		if cfg := loadWritten(t, yml, env); cfg.TLS.DNSProvider != "cloudflare" {
			t.Errorf("init %v over its own files: tls.dns_provider = %q, want cloudflare", again, cfg.TLS.DNSProvider)
		}
		if r := runInit(t, nil, nil, "", false, args(yml)...); r.code != 0 {
			t.Errorf("init %v over its own files with a token: %+v, want exit 0", args(yml), r)
		}
	})
	t.Run("edited", func(t *testing.T) {
		yml, _ := initDir(t)
		if r := runInit(t, nil, nil, "", false, args(yml)...); r.code != 0 {
			t.Fatalf("init %v: %+v, want exit 0", args(yml), r)
		}
		edited := readTestFile(t, yml) + "log:\n  level: debug\n"
		writeTestFile(t, yml, []byte(edited), 0o644)
		r := runInit(t, nil, nil, "", false, args(yml)...)
		if r.code != 2 || !strings.Contains(r.stderr, yml+" exists and is neither the file a package installs nor one kazari init wrote") || !strings.Contains(r.stderr, "--force") {
			t.Errorf("init %v over an edited file: %+v, want exit 2 naming the file and --force", args(yml), r)
		}
		if got := readTestFile(t, yml); got != edited {
			t.Errorf("init %v refused, but %s = %q, want it unchanged", args(yml), yml, got)
		}
		if r := runInit(t, nil, nil, "", false, args(yml, "--force")...); r.code != 0 {
			t.Fatalf("init %v: %+v, want exit 0", args(yml, "--force"), r)
		}
		if got := readTestFile(t, yml); got == edited {
			t.Errorf("init %v left %s as it was", args(yml, "--force"), yml)
		}
	})
}

type fakeSystemctl struct{ calls []string }

func (f *fakeSystemctl) run(_ context.Context, args ...string) error {
	f.calls = append(f.calls, strings.Join(args, " "))
	return nil
}

// fakeHost is a filesystem root with this binary at bin under it, such as /usr/local/bin/kazari.
func fakeHost(t *testing.T, root bool, bin string) (*cli.Systemd, *fakeSystemctl, string) {
	t.Helper()
	f := &fakeSystemctl{}
	dir := t.TempDir()
	exe := filepath.Join(dir, bin)
	writeTestFile(t, exe, []byte("#!/bin/sh\n"), 0o755)
	if err := os.MkdirAll(filepath.Join(dir, "etc", "systemd", "system"), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q): %v", filepath.Join(dir, "etc", "systemd", "system"), err)
	}
	sd := &cli.Systemd{Root: dir, Privileged: root, Executable: exe, Systemctl: f.run}
	return sd, f, filepath.Join(dir, "etc", "kazari", "kazari.yaml")
}

func TestInitSystemd(t *testing.T) {
	started := []string{"daemon-reload", "enable kazari.service", "restart kazari.service"}
	flags := func(yml string, extra ...string) []string {
		return append([]string{"--config", yml, "--base-domain", "art.mysite.dev", "--dns-provider", "self", "--no-check"}, extra...)
	}

	t.Run("installs the unit", func(t *testing.T) {
		sd, f, yml := fakeHost(t, true, "usr/local/bin/kazari")
		r := runInit(t, nil, sd, "", false, flags(yml, "--systemd")...)
		if r.code != 0 {
			t.Fatalf("init %v: %+v, want exit 0", flags(yml, "--systemd"), r)
		}
		unit := filepath.Join(sd.Root, "etc", "systemd", "system", "kazari.service")
		if got := readTestFile(t, unit); got != string(deploy.Unit) {
			t.Errorf("init --systemd wrote %s = %q, want deploy/kazari.service", unit, got)
		}
		if diff := cmp.Diff(started, f.calls); diff != "" {
			t.Errorf("init --systemd: systemctl calls (-want +got):\n%s", diff)
		}
		if !strings.Contains(r.stdout, "started the service from "+unit) || strings.Contains(r.stdout, "systemctl enable --now") {
			t.Errorf("init --systemd: stdout = %q, want the service started from %s", r.stdout, unit)
		}
	})
	t.Run("uses the package's unit", func(t *testing.T) {
		sd, f, yml := fakeHost(t, true, "usr/bin/kazari")
		writeTestFile(t, filepath.Join(sd.Root, "usr", "lib", "systemd", "system", "kazari.service"), deploy.Unit, 0o644)
		r := runInit(t, nil, sd, "", false, flags(yml, "--systemd")...)
		if r.code != 0 {
			t.Fatalf("init %v beside a package's unit: %+v, want exit 0", flags(yml, "--systemd"), r)
		}
		if unit := filepath.Join(sd.Root, "etc", "systemd", "system", "kazari.service"); fileExists(unit) {
			t.Errorf("init --systemd wrote %s beside the package's unit", unit)
		}
		if diff := cmp.Diff(started, f.calls); diff != "" {
			t.Errorf("init --systemd beside a package's unit: systemctl calls (-want +got):\n%s", diff)
		}
	})
	t.Run("asks", func(t *testing.T) {
		for _, tt := range []struct {
			answer string
			want   []string
		}{{"\n\n", started}, {"\nn\n", nil}} {
			sd, f, yml := fakeHost(t, true, "usr/local/bin/kazari")
			r := runInit(t, nil, sd, tt.answer, true, flags(yml)...)
			if r.code != 0 || !strings.Contains(r.stderr, "Install and start the kazari service with systemd? [Y/n]") {
				t.Fatalf("init answering %q: %+v, want exit 0 and the question", tt.answer, r)
			}
			if diff := cmp.Diff(tt.want, f.calls); diff != "" {
				t.Errorf("init answering %q: systemctl calls (-want +got):\n%s", tt.answer, diff)
			}
			if want := "Install and start the service: https://kazari.io/docs/install/#running-under-systemd"; tt.want == nil && !strings.Contains(r.stdout, want) {
				t.Errorf("init answering %q: stdout = %q, want %q", tt.answer, r.stdout, want)
			}
		}
	})
	t.Run("declined with the package's unit", func(t *testing.T) {
		sd, f, yml := fakeHost(t, true, "usr/bin/kazari")
		writeTestFile(t, filepath.Join(sd.Root, "usr", "lib", "systemd", "system", "kazari.service"), deploy.Unit, 0o644)
		r := runInit(t, nil, sd, "", false, flags(yml)...)
		want := "Start the service: sudo systemctl enable --now kazari"
		if r.code != 0 || len(f.calls) != 0 || !strings.Contains(r.stdout, want) {
			t.Errorf("init %v beside a package's unit: %+v, systemctl %q; want no calls and %q", flags(yml), r, f.calls, want)
		}
	})
	t.Run("refuses", func(t *testing.T) {
		user, _, userYml := fakeHost(t, false, "usr/local/bin/kazari")
		other, _, _ := fakeHost(t, true, "usr/local/bin/kazari")
		elsewhere, _, elsewhereYml := fakeHost(t, true, "opt/bin/kazari")
		shadowed, _, shadowedYml := fakeHost(t, true, "usr/bin/kazari")
		writeTestFile(t, filepath.Join(shadowed.Root, "usr", "local", "bin", "kazari"), []byte("#!/bin/sh\n"), 0o755)
		packaged, _, packagedYml := fakeHost(t, true, "usr/local/bin/kazari")
		writeTestFile(t, filepath.Join(packaged.Root, "usr", "lib", "systemd", "system", "kazari.service"),
			[]byte("[Service]\nExecSearchPath=/usr/bin\nExecStart=kazari serve\n"), 0o644)
		otherYml := filepath.Join(t.TempDir(), "kazari.yaml")
		for _, tt := range []struct {
			name string
			sd   *cli.Systemd
			yml  string
			want string
		}{
			{"no systemd", nil, otherYml, "systemd does not manage this host"},
			{"not root", user, userYml, "needs root"},
			{"another path", other, otherYml, "the unit reads " + filepath.Join(other.Root, "etc", "kazari", "kazari.yaml")},
			{"binary off the search path", elsewhere, elsewhereYml, "the unit starts kazari from /usr/local/bin or /usr/bin, and none of them holds it; install this binary there first: sudo install -m 0755 " + elsewhere.Executable + " /usr/local/bin/kazari"},
			{"another binary first", shadowed, shadowedYml, "the unit would start /usr/local/bin/kazari, not " + shadowed.Executable},
			{"package unit elsewhere", packaged, packagedYml, "the unit starts kazari from /usr/bin, and none of them holds it"},
		} {
			r := runInit(t, nil, tt.sd, "", false, flags(tt.yml, "--systemd")...)
			if r.code != 2 || !strings.Contains(r.stderr, tt.want) {
				t.Errorf("%s: init %v: %+v, want exit 2 naming %q", tt.name, flags(tt.yml, "--systemd"), r, tt.want)
			}
			if fileExists(tt.yml) {
				t.Errorf("%s: init %v wrote %s before refusing", tt.name, flags(tt.yml, "--systemd"), tt.yml)
			}
		}
		r := runInit(t, nil, other, "", false, flags(otherYml, "--systemd", "--no-systemd")...)
		if r.code != 2 {
			t.Errorf("init %v: %+v, want exit 2", flags(otherYml, "--systemd", "--no-systemd"), r)
		}
	})
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestInitNeedsAPath(t *testing.T) {
	args := []string{"--base-domain", "art.mysite.dev", "--dns-provider", "self"}
	r := runInit(t, nil, nil, "", false, args...)
	if r.code != 2 || !strings.Contains(r.stderr, "--config") {
		t.Errorf("init %v with no default configuration path: %+v, want exit 2 naming --config", args, r)
	}
}
