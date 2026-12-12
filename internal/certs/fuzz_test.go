package certs_test

import (
	"testing"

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
