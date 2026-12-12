package certs_test

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/miekg/dns"

	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/certs/certstest"
)

// local stands in for net.InterfaceAddrs on a host with the given addresses.
func local(ips ...string) func() ([]net.Addr, error) {
	return func() ([]net.Addr, error) {
		var out []net.Addr
		for _, ip := range ips {
			out = append(out, &net.IPNet{IP: net.ParseIP(ip), Mask: net.CIDRMask(32, 32)})
		}
		return out, nil
	}
}

func opts(w *certstest.World, localIPs ...string) certs.DelegationOptions {
	return certs.DelegationOptions{Nameservers: []string{w.Addr}, Port: w.Port, LocalAddrs: local(localIPs...)}
}

func TestCheckDelegation(t *testing.T) {
	zone := certs.ChallengeZone(base)
	tests := []struct {
		name string
		// setup arranges the world and returns this host's addresses; a responder for base is at 127.0.0.2.
		setup   func(t *testing.T, w *certstest.World) []string
		wantErr error
		wantMsg string
	}{
		{name: "delegated", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Delegate(base)
			w.Forward("127.0.0.2:" + w.Port)
			return []string{"127.0.0.2"}
		}},
		{name: "base domain is an alias", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Delegate(base)
			w.Alias(base, "parking.elsewhere.test")
			w.Forward("127.0.0.2:" + w.Port)
			return []string{"127.0.0.2"}
		}},
		{name: "another name for this host", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Delegate("ns.art.example.test")
			w.Host("ns.art.example.test", "127.0.0.2")
			w.Forward("127.0.0.2:" + w.Port)
			return []string{"127.0.0.2"}
		}},
		// The public address is the router's, which forwards the port but does not answer this host on it.
		{name: "behind nat", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Host(base, "127.0.0.4")
			w.Delegate(base)
			w.Forward("127.0.0.2:" + w.Port)
			return []string{"127.0.0.2"}
		}},
		{name: "router answers on its public address", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Host(base, "127.0.0.4")
			certstest.Stub(t, "127.0.0.4:"+w.Port, dns.RcodeRefused)
			w.Delegate(base)
			w.Forward("127.0.0.2:" + w.Port)
			return []string{"127.0.0.2"}
		}},
		{name: "no ns record", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			return []string{"127.0.0.2"}
		}, wantErr: certs.ErrNoDelegation, wantMsg: "add _acme-challenge." + base + " NS " + base},
		{name: "ns names another host", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Delegate("other.example.test")
			w.Host("other.example.test", "127.0.0.3")
			return []string{"127.0.0.2"}
		}, wantErr: certs.ErrUnreachable, wantMsg: "names other.example.test, not " + base + ": if that is not this host, change the record to " +
			strings.TrimSuffix(zone, ".") + " NS " + base},
		{name: "another program on the port", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Host(base, "127.0.0.4")
			certstest.Stub(t, "127.0.0.4:"+w.Port, dns.RcodeRefused)
			w.Delegate(base)
			return []string{"127.0.0.4"}
		}, wantMsg: "another program answers there"},
		{name: "not listening on this host's address", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Host(base, "127.0.0.4")
			w.Delegate(base)
			return []string{"127.0.0.4"}
		}, wantMsg: "is this host, but nothing answers there on port"},
		{name: "closed to the internet", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Delegate(base)
			return []string{"127.0.0.2"}
		}, wantErr: certs.ErrUnreachable, wantMsg: "allow 53/udp and 53/tcp from anywhere"},
		{name: "missing record remembered", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Delegate(base)
			w.Forward(certstest.Stub(t, "127.0.0.1:0", dns.RcodeNameError))
			return []string{"127.0.0.2"}
		}, wantErr: certs.ErrNotResolved, wantMsg: "may remember for up to an hour"},
		{name: "target does not resolve", setup: func(t *testing.T, w *certstest.World) []string {
			t.Helper()
			w.Delegate("gone.example.test")
			return []string{"127.0.0.2"}
		}, wantMsg: "gone.example.test does not resolve"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := certstest.NewWorld(t, base)
			r, _ := serve(t, "127.0.0.2:"+w.Port, certs.ResponderOptions{})
			c := challenge("one")
			if err := r.Present(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			localIPs := tt.setup(t, w)
			through, err := certs.CheckDelegation(t.Context(), base, zone, c.DNS01KeyAuthorization(), opts(w, localIPs...))
			switch {
			case tt.wantErr == nil && tt.wantMsg == "":
				if err != nil || through != w.Addr {
					t.Errorf("CheckDelegation(%s) = %q, %v; want %q, nil", tt.name, through, err, w.Addr)
				}
			case err == nil:
				t.Errorf("CheckDelegation(%s) = nil, want an error", tt.name)
			case tt.wantErr != nil && !errors.Is(err, tt.wantErr):
				t.Errorf("CheckDelegation(%s) = %v, want %v", tt.name, err, tt.wantErr)
			case !strings.Contains(err.Error(), tt.wantMsg):
				t.Errorf("CheckDelegation(%s) = %q, want it to contain %q", tt.name, err, tt.wantMsg)
			}
		})
	}
}

func TestCheckResponder(t *testing.T) {
	w := certstest.NewWorld(t, base)
	serve(t, "127.0.0.2:"+w.Port, certs.ResponderOptions{})
	w.Delegate(base)
	w.Forward("127.0.0.2:" + w.Port)
	through, err := certs.CheckResponder(t.Context(), base, opts(w, "127.0.0.2"))
	if err != nil || through != w.Addr {
		t.Errorf("CheckResponder = %q, %v; want %q, nil", through, err, w.Addr)
	}
}

func TestResponderWait(t *testing.T) {
	tests := []struct {
		name    string
		forward func(t *testing.T, w *certstest.World) string
		wantErr error
	}{
		{name: "reachable", forward: func(t *testing.T, w *certstest.World) string { t.Helper(); return "127.0.0.2:" + w.Port }},
		// The CA's resolvers may not have remembered it, so the order goes ahead.
		{name: "missing record remembered", forward: func(t *testing.T, w *certstest.World) string {
			t.Helper()
			return certstest.Stub(t, "127.0.0.1:0", dns.RcodeNameError)
		}},
		{name: "unreachable", forward: func(t *testing.T, w *certstest.World) string { t.Helper(); return "" }, wantErr: certs.ErrUnreachable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := certstest.NewWorld(t, base)
			w.Delegate(base)
			r, _ := serve(t, "127.0.0.2:"+w.Port, certs.ResponderOptions{LocalAddrs: local("127.0.0.2"), Delegation: opts(w)})
			w.Forward(tt.forward(t, w))
			c := challenge("one")
			if err := r.Present(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			if err := r.Wait(t.Context(), c); !errors.Is(err, tt.wantErr) {
				t.Errorf("Wait = %v, want %v", err, tt.wantErr)
			}
		})
	}
	t.Run("no delegation", func(t *testing.T) {
		w := certstest.NewWorld(t, base)
		r := certs.NewResponder(base, certs.ResponderOptions{Delegation: opts(w), Logger: discard()})
		if err := r.Wait(t.Context(), challenge("one")); !errors.Is(err, certs.ErrNoDelegation) {
			t.Errorf("Wait = %v, want ErrNoDelegation", err)
		}
	})
}

func TestEcho(t *testing.T) {
	_, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{})
	if err := certs.Echo(t.Context(), addr, base); err != nil {
		t.Errorf("Echo(responder) = %v", err)
	}
	other := certstest.Stub(t, "127.0.0.1:0", dns.RcodeRefused)
	if err := certs.Echo(t.Context(), other, base); err == nil {
		t.Error("Echo(another program) = nil, want an error")
	}
}
