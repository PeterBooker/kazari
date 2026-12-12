package certs_test

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/certs/certstest"
)

func opts(w *certstest.World) certs.DelegationOptions {
	return certs.DelegationOptions{Nameservers: []string{w.Addr}, Port: w.Port}
}

func TestCheckDelegation(t *testing.T) {
	zone := certs.ChallengeZone(base)
	tests := []struct {
		name string
		// responder is where this server's responder listens; "" for nowhere.
		responder string
		// other is an address where another program answers on the port.
		other   string
		ns      string
		alias   string // a CNAME target for the base domain
		hosts   map[string]string
		wantErr error
		wantMsg string
	}{
		{name: "delegated", responder: "127.0.0.2", ns: base + "."},
		{name: "base domain is an alias", responder: "127.0.0.2", ns: base + ".", alias: "parking.elsewhere.test"},
		{name: "no ns record", responder: "127.0.0.2", wantErr: certs.ErrNoDelegation,
			wantMsg: "add _acme-challenge." + base + " NS " + base},
		{name: "ns names another host", responder: "127.0.0.2", ns: "other.example.test.", hosts: map[string]string{"other.example.test.": "127.0.0.3"},
			wantMsg: "names other.example.test, which does not answer for it as this server: change it to _acme-challenge." + base + " NS " + base},
		{name: "ns names another name for this host", responder: "127.0.0.2", ns: "ns.art.example.test.", hosts: map[string]string{"ns.art.example.test.": "127.0.0.2"}},
		{name: "another program on the port", other: "127.0.0.2", ns: base + ".", wantMsg: "another program answers there"},
		{name: "port closed", ns: base + ".", wantMsg: "does not answer on port"},
		{name: "target does not resolve", responder: "127.0.0.2", ns: "gone.example.test.", wantMsg: "gone.example.test does not resolve"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := certstest.NewWorld(t, base)
			w.Delegate(tt.ns)
			if tt.alias != "" {
				w.Alias(base, tt.alias)
			}
			for name, ip := range tt.hosts {
				w.Host(name, ip)
			}
			want := "value"
			if tt.responder != "" {
				r, _ := serve(t, tt.responder+":"+w.Port, certs.ResponderOptions{})
				c := challenge("one")
				if err := r.Present(t.Context(), c); err != nil {
					t.Fatal(err)
				}
				want = c.DNS01KeyAuthorization()
			}
			if tt.other != "" {
				certstest.Refuser(t, tt.other+":"+w.Port)
			}
			err := certs.CheckDelegation(t.Context(), base, zone, want, opts(w))
			switch {
			case tt.wantErr == nil && tt.wantMsg == "":
				if err != nil {
					t.Errorf("CheckDelegation(%s) = %v, want nil", tt.name, err)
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
	t.Run("resolved", func(t *testing.T) {
		w := certstest.NewWorld(t, base)
		serve(t, "127.0.0.2:"+w.Port, certs.ResponderOptions{})
		w.Delegate(base)
		w.Forward("127.0.0.2:" + w.Port)
		through, err := certs.CheckResponder(t.Context(), base, opts(w))
		if err != nil || through != w.Addr {
			t.Errorf("CheckResponder = %q, %v; want %q, nil", through, err, w.Addr)
		}
	})
	t.Run("not resolved", func(t *testing.T) {
		w := certstest.NewWorld(t, base)
		w.Delegate(base)
		serve(t, "127.0.0.2:"+w.Port, certs.ResponderOptions{})
		_, err := certs.CheckResponder(t.Context(), base, opts(w))
		if !errors.Is(err, certs.ErrNotResolved) || !strings.Contains(err.Error(), "allow 53/udp and 53/tcp") {
			t.Errorf("CheckResponder = %v, want ErrNotResolved naming the ports", err)
		}
	})
}

func TestResponderWait(t *testing.T) {
	local := func(ip string) func() ([]net.Addr, error) {
		return func() ([]net.Addr, error) {
			return []net.Addr{&net.IPNet{IP: net.ParseIP(ip), Mask: net.CIDRMask(32, 32)}}, nil
		}
	}
	tests := []struct {
		name    string
		local   string
		wantErr bool
	}{
		// From behind NAT the public address often cannot be reached from the host itself.
		{name: "silent target elsewhere", local: "192.0.2.1"},
		{name: "silent target on this host", local: "127.0.0.4", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := certstest.NewWorld(t, base)
			w.Delegate(base)
			w.Host(base, "127.0.0.4")
			r := certs.NewResponder(base, certs.ResponderOptions{LocalAddrs: local(tt.local), Delegation: opts(w),
				Logger: discard()})
			c := challenge("one")
			if err := r.Present(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			err := r.Wait(t.Context(), c)
			if (err != nil) != tt.wantErr {
				t.Errorf("Wait = %v, want error %v", err, tt.wantErr)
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
	other := certstest.Refuser(t, "127.0.0.1:0")
	if err := certs.Echo(t.Context(), other, base); err == nil {
		t.Error("Echo(another program) = nil, want an error")
	}
}
