package certs_test

import (
	"encoding/base64"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/libdns/porkbun"
	"github.com/libdns/rfc2136"
	"github.com/miekg/dns"

	"github.com/PeterBooker/kazari/internal/certs"
)

func FuzzResponderAnswer(f *testing.F) {
	zone := certs.ChallengeZone(base)
	for _, q := range []struct {
		name  string
		qtype uint16
	}{
		{zone, dns.TypeTXT}, {zone, dns.TypeANY}, {zone, dns.TypeAXFR}, {"0123abcd._kazari-check." + zone, dns.TypeTXT},
		{"_kazari-check." + zone, dns.TypeNS}, {"www." + zone, dns.TypeA}, {base + ".", dns.TypeA}, {".", dns.TypeNS},
	} {
		m := new(dns.Msg)
		m.SetQuestion(q.name, q.qtype)
		m.SetEdns0(4096, true)
		b, err := m.Pack()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	r := certs.NewResponder(base, certs.ResponderOptions{})
	for _, token := range []string{"one", "two", "three", "four"} {
		if err := r.Present(f.Context(), challenge(token)); err != nil {
			f.Fatal(err)
		}
	}
	f.Fuzz(func(t *testing.T, packet []byte) {
		req := new(dns.Msg)
		if req.Unpack(packet) != nil {
			return
		}
		resp, _ := r.Answer(req)
		if resp == nil {
			if !req.Response {
				t.Errorf("Answer(%v) = nil for a query", req)
			}
			return
		}
		b, err := resp.Pack()
		if err != nil {
			t.Fatalf("Answer(%v) cannot be packed: %v", req, err)
		}
		if len(b) > certs.MaxAnswerBytes {
			t.Errorf("Answer(%v) is %d bytes, want at most %d", req, len(b), certs.MaxAnswerBytes)
		}
		if len(req.Question) == 1 && !dns.IsSubDomain(zone, dns.CanonicalName(req.Question[0].Name)) && len(resp.Answer)+len(resp.Ns) > 0 {
			t.Errorf("Answer(%v) answers a name outside the zone: %v", req, resp)
		}
	})
}

func FuzzNewDNSProvider(f *testing.F) {
	for _, c := range []struct{ provider, token, endpoint string }{
		{"rfc2136", "kazari:c2VjcmV0", "ns1.example.com"},
		{"rfc2136", "hmac-sha512.:kazari.:c2VjcmV0", "[2001:db8::1]:5353"},
		{"rfc2136", "HMAC-SHA1:k:", "2001:db8::1"},
		{"rfc2136", "c2VjcmV0:k:hmac-sha256", "ns1.example.com:53:53"},
		{"rfc2136", " k:c2VjcmV0", "ns1:0"},
		{"porkbun", "pk1_a:sk1_b", ""},
		{"porkbun", "pk1_a:sk1_b:", ""},
		{"porkbun", ":", ""},
	} {
		f.Add(c.provider, c.token, c.endpoint)
	}
	f.Fuzz(func(t *testing.T, provider, token, endpoint string) {
		if provider != "rfc2136" && provider != "porkbun" {
			return
		}
		p, err := certs.NewDNSProvider(certs.DNSConfig{Provider: provider, APIToken: token, Endpoint: endpoint})
		if err != nil {
			errs := []error{err}
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			}
			for _, e := range errs {
				if _, ok := errors.AsType[*certs.DNSFieldError](e); !ok {
					t.Errorf("NewDNSProvider(%q, %q, %q) error %q is not a DNSFieldError", provider, token, endpoint, e)
				}
			}
			return
		}
		switch r := certs.Unwrap(p).(type) {
		case *rfc2136.Provider:
			if _, _, err := net.SplitHostPort(r.Server); err != nil {
				t.Errorf("NewDNSProvider(%q, %q) Server = %q, which SplitHostPort refuses: %v", token, endpoint, r.Server, err)
			}
			if _, err := base64.StdEncoding.DecodeString(r.Key); err != nil {
				t.Errorf("NewDNSProvider(%q, %q) Key = %q, not base64: %v", token, endpoint, r.Key, err)
			}
			if !strings.HasSuffix(r.KeyAlg, ".") || r.KeyName == "" {
				t.Errorf("NewDNSProvider(%q, %q) KeyAlg = %q, KeyName = %q", token, endpoint, r.KeyAlg, r.KeyName)
			}
		case *porkbun.Provider:
			if r.APIKey+":"+r.APISecretKey != token || strings.Contains(r.APIKey, ":") || r.APISecretKey == "" {
				t.Errorf("NewDNSProvider(porkbun, %q) = key %q, secret %q", token, r.APIKey, r.APISecretKey)
			}
		default:
			t.Errorf("NewDNSProvider(%q) built %T", provider, r)
		}
	})
}
