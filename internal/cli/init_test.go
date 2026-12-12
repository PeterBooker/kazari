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
	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/config"
)

// initDir is a directory for kazari init to write into, and the paths it writes.
func initDir(t *testing.T) (yml, env string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "etc")
	return filepath.Join(dir, "kazari.yaml"), filepath.Join(dir, "kazari.env")
}

// runInit answers on a terminal when stdin is given, else on none.
func runInit(t *testing.T, vars map[string]string, sd *cli.Systemd, stdin string, terminal bool, args ...string) result {
	t.Helper()
	in := strings.NewReader(stdin)
	e := cli.Env{Stdin: in, LookupEnv: envMap(vars), Systemd: sd}
	if terminal {
		e.IsTerminal = func(stream any) bool { return stream == in }
	}
	return runEnv(t, e, append([]string{"init"}, args...)...)
}

func loadWritten(t *testing.T, yml, env string) config.Config {
	t.Helper()
	cfg, _, err := config.Load(yml, env)
	if err != nil {
		t.Fatalf("config.Load(%q, %q) of what init wrote: %v", yml, env, err)
	}
	return cfg
}

func TestInitFromFlags(t *testing.T) {
	yml, env := initDir(t)
	r := runInit(t, map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "tok-123"}, nil, "", false,
		"--config", yml, "--base-domain", "art.mysite.dev", "--email", "ops@mysite.dev", "--dns-provider", "cloudflare", "--no-check")
	if r.code != 0 {
		t.Fatalf("init: %+v", r)
	}
	cfg := loadWritten(t, yml, env)
	got := []string{cfg.BaseDomain, cfg.TLS.Email, cfg.TLS.DNSProvider, cfg.TLS.DNS.APIToken}
	if diff := cmp.Diff([]string{"art.mysite.dev", "ops@mysite.dev", "cloudflare", "tok-123"}, got); diff != "" {
		t.Errorf("written configuration (-want +got):\n%s", diff)
	}
	for path, mode := range map[string]fs.FileMode{yml: 0o644, env: 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("stat %s = %v, %v; want mode %v", path, info, err, mode)
		}
	}
	b, err := os.ReadFile(yml)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "tok-123") {
		t.Errorf("kazari.yaml holds the token:\n%s", b)
	}
	for _, want := range []string{"wrote " + yml, "wrote " + env + " (mode 0600)", "config       ok", "Start the server: kazari serve --config " + yml, "kazari admin setup-link"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
		}
	}
	if r.stderr != "" {
		t.Errorf("init asked or warned without a terminal: %s", r.stderr)
	}
}

func TestInitMissingAnswers(t *testing.T) {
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
		{"no user", map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "k"}, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "namecheap"}, "give it with --dns user=..."},
		{"unknown dns key", nil, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "self", "--dns", "zone=x"}, "--dns zone: not a key of tls.dns; the keys are api_token, "},
		{"token with a quote", map[string]string{"KAZARI_TLS_DNS_API_TOKEN": "it's"}, []string{"--base-domain", "art.mysite.dev", "--dns-provider", "cloudflare"}, "KAZARI_TLS_DNS_API_TOKEN: holds a quote"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			yml, env := initDir(t)
			r := runInit(t, tt.vars, nil, "", false, append([]string{"--config", yml, "--no-check"}, tt.args...)...)
			if r.code == 0 || !strings.Contains(r.stderr, tt.want) {
				t.Errorf("init %v: %+v, want a failure naming %q", tt.args, r, tt.want)
			}
			for _, p := range []string{yml, env} {
				if _, err := os.Stat(p); err == nil {
					t.Errorf("init %v wrote %s before every answer was valid", tt.args, p)
				}
			}
		})
	}
}

func TestInitAsks(t *testing.T) {
	yml, env := initDir(t)
	answers := "art.example.com\nart.mysite.dev\n\nnamecheap\nkey with spaces#1\napiuser\n"
	r := runInit(t, nil, nil, answers, true, "--config", yml, "--no-check")
	if r.code != 0 {
		t.Fatalf("init: %+v", r)
	}
	cfg := loadWritten(t, yml, env)
	got := []string{cfg.BaseDomain, cfg.TLS.Email, cfg.TLS.DNSProvider, cfg.TLS.DNS.APIToken, cfg.TLS.DNS.User}
	if diff := cmp.Diff([]string{"art.mysite.dev", "", "namecheap", "key with spaces#1", "apiuser"}, got); diff != "" {
		t.Errorf("written configuration (-want +got):\n%s", diff)
	}
	for _, want := range []string{"is the example placeholder", "(Enter to leave it empty)", "[cloudflare]", "API token for namecheap", "tls.dns.user for namecheap"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("questions lack %q:\n%s", want, r.stderr)
		}
	}
	if strings.Contains(r.stderr, "tls.dns.endpoint") || strings.Contains(r.stderr, "tls.dns.client_ip") {
		t.Errorf("init asked for an optional key:\n%s", r.stderr)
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
		t.Errorf("init with too few answers: %+v", r)
	}
}

func TestInitSelf(t *testing.T) {
	yml, env := initDir(t)
	r := runInit(t, nil, nil, "art.mysite.dev\n\nself\n", true, "--config", yml, "--no-check")
	if r.code != 0 {
		t.Fatalf("init: %+v", r)
	}
	if cfg := loadWritten(t, yml, env); cfg.TLS.DNSProvider != "self" {
		t.Errorf("tls.dns_provider = %q, want self", cfg.TLS.DNSProvider)
	}
	b, err := os.ReadFile(yml)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "api_token") || strings.Contains(string(b), "replace the three lines above") {
		t.Errorf("kazari.yaml for self keeps the token's lines:\n%s", b)
	}
	record := "_acme-challenge.art.mysite.dev.  NS  art.mysite.dev."
	if !strings.Contains(r.stderr, record) || !strings.Contains(r.stdout, record) || !strings.Contains(r.stdout, "port 53") {
		t.Errorf("init for self does not name the NS record and port 53: %+v", r)
	}
	if strings.Contains(r.stderr, "API token") {
		t.Errorf("init asked self for a token:\n%s", r.stderr)
	}
}

// TestInitEveryProvider answers every question init asks a provider, so a provider added
// to config fails here if what init writes for it does not load.
func TestInitEveryProvider(t *testing.T) {
	for _, p := range config.DNSProviders {
		t.Run(p, func(t *testing.T) {
			yml, env := initDir(t)
			answers := "art.mysite.dev\n\n" + p + "\n" + strings.Repeat("answer-1\n", 8)
			r := runInit(t, nil, nil, answers, true, "--config", yml, "--no-check")
			if r.code != 0 {
				t.Fatalf("init with %s: %+v", p, r)
			}
			if cfg := loadWritten(t, yml, env); cfg.TLS.DNSProvider != p {
				t.Errorf("tls.dns_provider = %q, want %q", cfg.TLS.DNSProvider, p)
			}
		})
	}
}

func TestInitExistingFiles(t *testing.T) {
	args := func(yml string, extra ...string) []string {
		return append([]string{"--config", yml, "--base-domain", "art.mysite.dev", "--dns-provider", "self", "--no-check"}, extra...)
	}
	write := func(t *testing.T, path string, b []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("as a package installs them", func(t *testing.T) {
		yml, env := initDir(t)
		write(t, yml, deploy.Config)
		write(t, env, deploy.Env)
		if r := runInit(t, nil, nil, "", false, args(yml)...); r.code != 0 {
			t.Fatalf("init over the shipped files: %+v", r)
		}
		if cfg := loadWritten(t, yml, env); cfg.BaseDomain != "art.mysite.dev" {
			t.Errorf("base_domain = %q, want art.mysite.dev", cfg.BaseDomain)
		}
	})
	t.Run("edited", func(t *testing.T) {
		yml, env := initDir(t)
		edited := []byte("KAZARI_TLS_DNS_API_TOKEN=mine\n")
		write(t, env, edited)
		r := runInit(t, nil, nil, "", false, args(yml)...)
		if r.code != 2 || !strings.Contains(r.stderr, env+" exists and is not the file a package installs") || !strings.Contains(r.stderr, "--force") {
			t.Errorf("init over an edited file: %+v, want exit 2 naming the file and --force", r)
		}
		if b, _ := os.ReadFile(env); string(b) != string(edited) {
			t.Errorf("%s = %q after a refusal, want it unchanged", env, b)
		}
		if _, err := os.Stat(yml); err == nil {
			t.Errorf("init wrote %s after refusing %s", yml, env)
		}
		if r := runInit(t, nil, nil, "", false, args(yml, "--force")...); r.code != 0 {
			t.Fatalf("init --force: %+v", r)
		}
		if b, _ := os.ReadFile(env); string(b) == string(edited) {
			t.Errorf("init --force left %s as it was", env)
		}
	})
}

type fakeSystemctl struct{ calls []string }

func (f *fakeSystemctl) run(_ context.Context, args ...string) error {
	f.calls = append(f.calls, strings.Join(args, " "))
	return nil
}

func TestInitSystemd(t *testing.T) {
	started := []string{"daemon-reload", "enable kazari.service", "restart kazari.service"}
	host := func(t *testing.T, yml string, root bool) (*cli.Systemd, *fakeSystemctl) {
		t.Helper()
		f := &fakeSystemctl{}
		dir := t.TempDir()
		return &cli.Systemd{
			UnitDirs:   []string{filepath.Join(dir, "etc"), filepath.Join(dir, "usr")},
			ConfigPath: yml,
			Root:       root,
			Systemctl:  f.run,
		}, f
	}
	flags := func(yml string, extra ...string) []string {
		return append([]string{"--config", yml, "--base-domain", "art.mysite.dev", "--dns-provider", "self", "--no-check"}, extra...)
	}

	t.Run("installs the unit", func(t *testing.T) {
		yml, _ := initDir(t)
		sd, f := host(t, yml, true)
		if err := os.MkdirAll(sd.UnitDirs[0], 0o755); err != nil {
			t.Fatal(err)
		}
		r := runInit(t, nil, sd, "", false, flags(yml, "--systemd")...)
		if r.code != 0 {
			t.Fatalf("init --systemd: %+v", r)
		}
		unit := filepath.Join(sd.UnitDirs[0], "kazari.service")
		if b, err := os.ReadFile(unit); err != nil || string(b) != string(deploy.Unit) {
			t.Errorf("%s = %v; want deploy/kazari.service", unit, err)
		}
		if diff := cmp.Diff(started, f.calls); diff != "" {
			t.Errorf("systemctl calls (-want +got):\n%s", diff)
		}
		if !strings.Contains(r.stdout, "started the service from "+unit) || strings.Contains(r.stdout, "systemctl enable --now") {
			t.Errorf("stdout:\n%s", r.stdout)
		}
	})
	t.Run("uses the package's unit", func(t *testing.T) {
		yml, _ := initDir(t)
		sd, f := host(t, yml, true)
		pkg := filepath.Join(sd.UnitDirs[1], "kazari.service")
		if err := os.MkdirAll(sd.UnitDirs[1], 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pkg, deploy.Unit, 0o644); err != nil {
			t.Fatal(err)
		}
		r := runInit(t, nil, sd, "", false, flags(yml, "--systemd")...)
		if r.code != 0 {
			t.Fatalf("init --systemd: %+v", r)
		}
		if _, err := os.Stat(filepath.Join(sd.UnitDirs[0], "kazari.service")); err == nil {
			t.Error("init wrote a second unit beside the package's")
		}
		if diff := cmp.Diff(started, f.calls); diff != "" {
			t.Errorf("systemctl calls (-want +got):\n%s", diff)
		}
	})
	t.Run("asks", func(t *testing.T) {
		for _, tt := range []struct {
			answer string
			want   []string
		}{{"\n\n", started}, {"\nn\n", nil}} {
			yml, _ := initDir(t)
			sd, f := host(t, yml, true)
			if err := os.MkdirAll(sd.UnitDirs[0], 0o755); err != nil {
				t.Fatal(err)
			}
			r := runInit(t, nil, sd, tt.answer, true, flags(yml)...)
			if r.code != 0 || !strings.Contains(r.stderr, "Install and start the kazari service with systemd? [Y/n]") {
				t.Fatalf("init answering %q: %+v", tt.answer, r)
			}
			if diff := cmp.Diff(tt.want, f.calls); diff != "" {
				t.Errorf("answering %q, systemctl calls (-want +got):\n%s", tt.answer, diff)
			}
			if tt.want == nil && !strings.Contains(r.stdout, "Install and start the service: https://kazari.io/docs/install/#running-under-systemd") {
				t.Errorf("declined, stdout lacks how to start the service:\n%s", r.stdout)
			}
		}
	})
	t.Run("declined with the package's unit", func(t *testing.T) {
		yml, _ := initDir(t)
		sd, f := host(t, yml, true)
		if err := os.MkdirAll(sd.UnitDirs[1], 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd.UnitDirs[1], "kazari.service"), deploy.Unit, 0o644); err != nil {
			t.Fatal(err)
		}
		r := runInit(t, nil, sd, "", false, flags(yml)...)
		if r.code != 0 || len(f.calls) != 0 || !strings.Contains(r.stdout, "Start the service: sudo systemctl enable --now kazari") {
			t.Errorf("init without --systemd beside the package's unit: %+v, systemctl %v; want no calls and the command that starts it", r, f.calls)
		}
	})
	t.Run("refuses", func(t *testing.T) {
		yml, _ := initDir(t)
		root, _ := host(t, yml, true)
		user, _ := host(t, yml, false)
		other, _ := host(t, filepath.Join(t.TempDir(), "kazari.yaml"), true)
		for _, tt := range []struct {
			name string
			sd   *cli.Systemd
			want string
		}{
			{"no systemd", nil, "systemd does not manage this host"},
			{"not root", user, "needs root"},
			{"another path", other, "the unit reads " + other.ConfigPath},
		} {
			r := runInit(t, nil, tt.sd, "", false, flags(yml, "--systemd")...)
			if r.code != 2 || !strings.Contains(r.stderr, tt.want) {
				t.Errorf("%s: init --systemd: %+v, want exit 2 naming %q", tt.name, r, tt.want)
			}
			if _, err := os.Stat(yml); err == nil {
				t.Errorf("%s: init --systemd wrote %s before refusing", tt.name, yml)
			}
		}
		r := runInit(t, nil, root, "", false, flags(yml, "--systemd", "--no-systemd")...)
		if r.code != 2 {
			t.Errorf("init --systemd --no-systemd: %+v, want exit 2", r)
		}
	})
}

func TestInitNeedsAPath(t *testing.T) {
	r := runInit(t, nil, nil, "", false, "--base-domain", "art.mysite.dev", "--dns-provider", "self")
	if r.code != 2 || !strings.Contains(r.stderr, "--config") {
		t.Errorf("init with no default configuration path: %+v, want exit 2 naming --config", r)
	}
}
