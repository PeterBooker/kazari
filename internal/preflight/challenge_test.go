package preflight

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/certs/certstest"
	"github.com/PeterBooker/kazari/internal/config"
)

func builtinConfig(t *testing.T, w *certstest.World) (config.Config, Options) {
	t.Helper()
	cfg := acmeConfig(t)
	cfg.TLS.DNSProvider, cfg.TLS.DNS.APIToken = certs.Builtin, ""
	cfg.Listen.DNS = "127.0.0.2:" + w.Port
	return cfg, Options{Lookup: lookupAll("203.0.113.10"), LocalAddrs: localAddrs("203.0.113.10"),
		Nameservers: []string{w.Addr}, DNSPort: w.Port}
}

func TestDNSChallenge(t *testing.T) {
	tests := []struct {
		name string
		// setup arranges the world; it may start a program on listen.dns.
		setup  func(t *testing.T, w *certstest.World, cfg config.Config)
		status Status
		want   string
	}{
		{name: "delegated", setup: func(t *testing.T, w *certstest.World, cfg config.Config) {
			t.Helper()
			w.Delegate(cfg.BaseDomain)
			w.Forward(cfg.Listen.DNS)
		}, status: OK, want: "the delegation of _acme-challenge.art.example.test reaches this server, checked through 127.0.0.1:"},
		{name: "kazari running", setup: func(t *testing.T, w *certstest.World, cfg config.Config) {
			t.Helper()
			w.Delegate(cfg.BaseDomain)
			w.Forward(cfg.Listen.DNS)
			running(t, cfg)
		}, status: OK, want: "reaches this server"},
		{name: "no ns record",
			status: Fail, want: "add _acme-challenge.art.example.test NS art.example.test"},
		{name: "closed to the internet", setup: func(t *testing.T, w *certstest.World, cfg config.Config) {
			t.Helper()
			w.Delegate(cfg.BaseDomain)
		}, status: Warn, want: "allow 53/udp and 53/tcp"},
		{name: "another program on the port", setup: func(t *testing.T, w *certstest.World, cfg config.Config) {
			t.Helper()
			w.Delegate(cfg.BaseDomain)
			certstest.Refuser(t, cfg.Listen.DNS)
		}, status: Fail, want: "is held by another program, not Kazari: stop it, or set listen.dns"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := certstest.NewWorld(t, "art.example.test")
			cfg, opts := builtinConfig(t, w)
			if tt.setup != nil {
				tt.setup(t, w, cfg)
			}
			findings := Run(t.Context(), cfg, opts)
			if tok := byCheck(findings, "dns token"); len(tok) != 0 {
				t.Errorf("dns token = %+v, want none with the built-in responder", tok)
			}
			got := byCheck(findings, "dns challenge")
			if len(got) != 1 || got[0].Status != tt.status || !strings.Contains(got[0].Detail, tt.want) {
				t.Errorf("dns challenge = %+v, want one %s containing %q", got, tt.status, tt.want)
			}
		})
	}
}

func TestDNSChallengePort(t *testing.T) {
	w := certstest.NewWorld(t, "art.example.test")
	cfg, _ := builtinConfig(t, w)
	findings := byCheck(Run(t.Context(), cfg, Options{Lookup: lookupAll("203.0.113.10"), LocalAddrs: localAddrs("203.0.113.10"),
		Nameservers: []string{w.Addr}, DNSPort: w.Port}), "ports")
	if len(findings) != 3 || findings[2].Status != OK || !strings.Contains(findings[2].Detail, cfg.Listen.DNS+" is free on udp and tcp") {
		t.Errorf("ports = %+v, want listen.dns free last", findings)
	}

	running(t, cfg)
	findings = byCheck(Run(t.Context(), cfg, Options{Lookup: lookupAll("203.0.113.10"), LocalAddrs: localAddrs("203.0.113.10"),
		Nameservers: []string{w.Addr}, DNSPort: w.Port}), "ports")
	if len(findings) != 3 || findings[2].Status != Warn || !strings.Contains(findings[2].Detail, "in use on udp or tcp") {
		t.Errorf("ports with Kazari running = %+v, want listen.dns in use", findings)
	}
}

func TestDescribeBuiltin(t *testing.T) {
	cfg := acmeConfig(t)
	cfg.TLS.DNSProvider = certs.Builtin
	cfg.Listen.DNS = ":53"
	if got := Describe(cfg, config.Origin{}); !strings.Contains(got, "mode acme via the built-in responder on :53") {
		t.Errorf("Describe(builtin) = %q", got)
	}
}

// running stands in for a Kazari that holds listen.dns.
func running(t *testing.T, cfg config.Config) {
	t.Helper()
	r := certs.NewResponder(cfg.BaseDomain, certs.ResponderOptions{Addr: cfg.Listen.DNS, Logger: slog.New(slog.DiscardHandler)})
	if err := r.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}
