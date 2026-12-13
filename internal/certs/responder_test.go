package certs_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/mholt/acmez/v3/acme"
	"github.com/miekg/dns"

	"github.com/PeterBooker/kazari/internal/certs"
)

const base = "art.example.test"

var fixedNow = func() time.Time { return time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC) }

// serve starts a responder for base on addr and returns it with its address.
func serve(t *testing.T, addr string, opts certs.ResponderOptions) (*certs.Responder, string) {
	t.Helper()
	opts.Addr = addr
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Now == nil {
		opts.Now = fixedNow
	}
	r := certs.NewResponder(base, opts)
	if err := r.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve = %v", err)
		}
	})
	return r, r.Addrs()[0]
}

func challenge(token string) acme.Challenge {
	return acme.Challenge{Type: acme.ChallengeTypeDNS01, Identifier: acme.Identifier{Type: "dns", Value: base},
		KeyAuthorization: token + ".thumbprint"}
}

func ask(t *testing.T, network, server, name string, qtype uint16, edns bool) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(name, qtype)
	m.RecursionDesired = false
	if edns {
		m.SetEdns0(1232, false)
	}
	c := &dns.Client{Net: network, Timeout: 5 * time.Second}
	resp, _, err := c.Exchange(m, server)
	if err != nil {
		t.Fatalf("ask %s %s %s: %v", network, name, dns.TypeToString[qtype], err)
	}
	return resp
}

type shape struct {
	Rcode  string
	AA     bool
	Answer []string
	Ns     []string
}

func shapeOf(m *dns.Msg) shape {
	s := shape{Rcode: dns.RcodeToString[m.Rcode], AA: m.Authoritative}
	for _, rr := range m.Answer {
		s.Answer = append(s.Answer, rrString(rr))
	}
	for _, rr := range m.Ns {
		s.Ns = append(s.Ns, dns.TypeToString[rr.Header().Rrtype])
	}
	slices.Sort(s.Answer)
	return s
}

func rrString(rr dns.RR) string {
	switch rr := rr.(type) {
	case *dns.TXT:
		return "TXT " + strings.Join(rr.Txt, "")
	case *dns.NS:
		return "NS " + rr.Ns
	}
	return dns.TypeToString[rr.Header().Rrtype]
}

func TestResponderAnswers(t *testing.T) {
	r, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{})
	one, two := challenge("one"), challenge("two")
	for _, c := range []acme.Challenge{one, two} {
		if err := r.Present(t.Context(), c); err != nil {
			t.Fatalf("Present: %v", err)
		}
	}
	zone := "_acme-challenge." + base + "."
	tests := []struct {
		name  string
		qname string
		qtype uint16
		want  shape
	}{
		{name: "challenge values", qname: zone, qtype: dns.TypeTXT, want: shape{Rcode: "NOERROR", AA: true,
			Answer: []string{"TXT " + one.DNS01KeyAuthorization(), "TXT " + two.DNS01KeyAuthorization()}}},
		{name: "randomised case", qname: "_ACME-challenge.ArT.example.TEST.", qtype: dns.TypeTXT, want: shape{Rcode: "NOERROR", AA: true,
			Answer: []string{"TXT " + one.DNS01KeyAuthorization(), "TXT " + two.DNS01KeyAuthorization()}}},
		{name: "soa", qname: zone, qtype: dns.TypeSOA, want: shape{Rcode: "NOERROR", AA: true, Answer: []string{"SOA"}}},
		{name: "ns", qname: zone, qtype: dns.TypeNS, want: shape{Rcode: "NOERROR", AA: true, Answer: []string{"NS " + base + "."}}},
		{name: "other type", qname: zone, qtype: dns.TypeA, want: shape{Rcode: "NOERROR", AA: true, Ns: []string{"SOA"}}},
		{name: "any", qname: zone, qtype: dns.TypeANY, want: shape{Rcode: "NOERROR", AA: true, Ns: []string{"SOA"}}},
		{name: "echo", qname: "0123abcd._kazari-check." + zone, qtype: dns.TypeTXT, want: shape{Rcode: "NOERROR", AA: true,
			Answer: []string{"TXT 0123abcd"}}},
		{name: "echo upper case", qname: "0123ABCD._kazari-check." + zone, qtype: dns.TypeTXT, want: shape{Rcode: "NOERROR", AA: true,
			Answer: []string{"TXT 0123abcd"}}},
		{name: "echo other type", qname: "0123abcd._kazari-check." + zone, qtype: dns.TypeA, want: shape{Rcode: "NOERROR", AA: true, Ns: []string{"SOA"}}},
		{name: "echo parent", qname: "_kazari-check." + zone, qtype: dns.TypeTXT, want: shape{Rcode: "NOERROR", AA: true, Ns: []string{"SOA"}}},
		{name: "echo not hex", qname: "nothex._kazari-check." + zone, qtype: dns.TypeTXT, want: shape{Rcode: "NXDOMAIN", AA: true, Ns: []string{"SOA"}}},
		{name: "echo too long", qname: strings.Repeat("a", 33) + "._kazari-check." + zone, qtype: dns.TypeTXT,
			want: shape{Rcode: "NXDOMAIN", AA: true, Ns: []string{"SOA"}}},
		{name: "other name in zone", qname: "www." + zone, qtype: dns.TypeTXT, want: shape{Rcode: "NXDOMAIN", AA: true, Ns: []string{"SOA"}}},
		{name: "outside zone", qname: base + ".", qtype: dns.TypeA, want: shape{Rcode: "REFUSED"}},
		{name: "zone transfer", qname: zone, qtype: dns.TypeAXFR, want: shape{Rcode: "REFUSED"}},
	}
	for _, tt := range tests {
		for _, network := range []string{"udp", "tcp"} {
			t.Run(tt.name+" "+network, func(t *testing.T) {
				resp := ask(t, network, addr, tt.qname, tt.qtype, false)
				if diff := cmp.Diff(tt.want, shapeOf(resp)); diff != "" {
					t.Errorf("ask %s %s: (-want +got)\n%s", tt.qname, dns.TypeToString[tt.qtype], diff)
				}
				if len(resp.Question) != 1 || resp.Question[0].Name != tt.qname {
					t.Errorf("ask %s: question %v, want it echoed as sent", tt.qname, resp.Question)
				}
			})
		}
	}
}

func TestResponderNotQuery(t *testing.T) {
	_, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{})
	tests := []struct {
		name string
		edit func(*dns.Msg)
		// want is the rcode, or -1 for no answer at all.
		want int
	}{
		{name: "chaos class", edit: func(m *dns.Msg) { m.Question[0].Qclass = dns.ClassCHAOS }, want: dns.RcodeNotImplemented},
		{name: "notify", edit: func(m *dns.Msg) { m.Opcode = dns.OpcodeNotify }, want: -1},
		{name: "update", edit: func(m *dns.Msg) { m.Opcode = dns.OpcodeUpdate }, want: -1},
		{name: "two questions", edit: func(m *dns.Msg) { m.Question = append(m.Question, m.Question[0]) }, want: -1},
		{name: "a response", edit: func(m *dns.Msg) { m.Response = true }, want: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := new(dns.Msg)
			m.SetQuestion("_acme-challenge."+base+".", dns.TypeTXT)
			tt.edit(m)
			resp, _, err := (&dns.Client{Timeout: 300 * time.Millisecond}).Exchange(m, addr)
			switch {
			case tt.want == -1 && err == nil:
				t.Errorf("%s: answered %s, want no answer", tt.name, dns.RcodeToString[resp.Rcode])
			case tt.want == -1:
			case err != nil:
				t.Fatalf("%s: %v", tt.name, err)
			case resp.Rcode != tt.want || len(resp.Answer) != 0:
				t.Errorf("%s: rcode %s with %d answers, want %s and none", tt.name, dns.RcodeToString[resp.Rcode], len(resp.Answer), dns.RcodeToString[tt.want])
			}
		})
	}
}

func TestResponderEDNS(t *testing.T) {
	_, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{})
	if resp := ask(t, "udp", addr, "_acme-challenge."+base+".", dns.TypeSOA, true); resp.IsEdns0() == nil {
		t.Error("an EDNS query got no OPT record back")
	}
	if resp := ask(t, "udp", addr, "_acme-challenge."+base+".", dns.TypeSOA, false); resp.IsEdns0() != nil {
		t.Error("a query without EDNS got an OPT record back")
	}
}

func TestResponderNegativeTTL(t *testing.T) {
	_, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{})
	resp := ask(t, "udp", addr, "_acme-challenge."+base+".", dns.TypeTXT, false)
	if len(resp.Ns) != 1 {
		t.Fatalf("no record yet: authority %v, want the SOA", resp.Ns)
	}
	soa := resp.Ns[0].(*dns.SOA)
	if soa.Hdr.Ttl > 1 || soa.Minttl > 1 {
		t.Errorf("SOA TTL %d, minimum %d; want 1 and 1, so a missing record is not remembered", soa.Hdr.Ttl, soa.Minttl)
	}
}

func TestResponderCleanUp(t *testing.T) {
	r, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{})
	c := challenge("one")
	for range 2 {
		if err := r.Present(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	zone := "_acme-challenge." + base + "."
	if err := r.CleanUp(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if got := shapeOf(ask(t, "udp", addr, zone, dns.TypeTXT, false)).Answer; len(got) != 1 {
		t.Errorf("after one of two CleanUps: answers %v, want the value still served", got)
	}
	if err := r.CleanUp(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if got := shapeOf(ask(t, "udp", addr, zone, dns.TypeTXT, false)).Answer; len(got) != 0 {
		t.Errorf("after both CleanUps: answers %v, want none", got)
	}
}

func TestResponderOutsideZone(t *testing.T) {
	r := certs.NewResponder(base, certs.ResponderOptions{})
	c := challenge("one")
	c.Identifier.Value = "other.example.test"
	if err := r.Present(t.Context(), c); err == nil {
		t.Error("Present for a name outside the zone succeeded")
	}
}

func TestResponderValueCap(t *testing.T) {
	r := certs.NewResponder(base, certs.ResponderOptions{})
	var err error
	for i := range 100 {
		if err = r.Present(t.Context(), challenge(strings.Repeat("x", i+1))); err != nil {
			break
		}
	}
	if err == nil {
		t.Fatal("Present accepted 100 challenges at once")
	}
	long := certs.NewResponder(strings.Repeat("a", 60)+"."+strings.Repeat("b", 60)+"."+strings.Repeat("c", 60)+".test", certs.ResponderOptions{})
	for i := 0; ; i++ {
		c := challenge(strings.Repeat("y", i+1))
		c.Identifier.Value = strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + ".test"
		if long.Present(t.Context(), c) != nil {
			break
		}
	}
	m := new(dns.Msg)
	m.SetQuestion(certs.ChallengeZone(strings.Repeat("a", 60)+"."+strings.Repeat("b", 60)+"."+strings.Repeat("c", 60)+".test"), dns.TypeTXT)
	resp, _ := long.Answer(m)
	packed, err := resp.Pack()
	if err != nil {
		t.Fatal(err)
	}
	if len(packed) > certs.MaxAnswerBytes || resp.Truncated {
		t.Errorf("every value under a long base domain: %d bytes, truncated %v; want at most %d, whole", len(packed), resp.Truncated, certs.MaxAnswerBytes)
	}
}

func TestResponderRateLimit(t *testing.T) {
	_, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{})
	answered := 0
	for range 45 {
		m := new(dns.Msg)
		m.SetQuestion("_acme-challenge."+base+".", dns.TypeSOA)
		if _, _, err := (&dns.Client{Timeout: 200 * time.Millisecond}).Exchange(m, addr); err == nil {
			answered++
		}
	}
	// The clock is fixed, so the bucket never refills.
	if answered != 40 {
		t.Errorf("45 queries from one address with a fixed clock: %d answered, want the burst of 40", answered)
	}
}

func TestResponderTCPQueriesPerConnection(t *testing.T) {
	_, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{})
	conn, err := dns.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	answered := 0
	for range 30 {
		m := new(dns.Msg)
		m.SetQuestion("_acme-challenge."+base+".", dns.TypeSOA)
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		if conn.WriteMsg(m) != nil {
			break
		}
		if _, err := conn.ReadMsg(); err != nil {
			break
		}
		answered++
	}
	if answered == 0 || answered >= 30 {
		t.Errorf("30 queries on one TCP connection: %d answered, want a cap", answered)
	}
}

func TestResponderLogsChallenge(t *testing.T) {
	h := &recorder{}
	r, addr := serve(t, "127.0.0.1:0", certs.ResponderOptions{Logger: slog.New(h)})
	ask(t, "udp", addr, "_acme-challenge."+base+".", dns.TypeTXT, false)
	if h.count("challenge record served") != 0 {
		t.Error("a query with no order in flight was logged")
	}
	if err := r.Present(t.Context(), challenge("one")); err != nil {
		t.Fatal(err)
	}
	ask(t, "udp", addr, "_acme-challenge."+base+".", dns.TypeTXT, false)
	if h.count("challenge record served") != 1 {
		t.Error("the CA's query for the record was not logged")
	}
}

func TestListenDNSFallback(t *testing.T) {
	// Stands in for systemd-resolved, which holds the port on one address with SO_REUSEADDR.
	held, err := certs.ListenDNS(t.Context(), "127.0.0.53:0", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	_, port, _ := net.SplitHostPort(held.Addrs[0])

	locals := func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("127.0.0.4"), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP("127.0.0.53"), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
		}, nil
	}
	r, _ := serve(t, ":"+port, certs.ResponderOptions{LocalAddrs: locals})
	want := []string{"127.0.0.4:" + port}
	if diff := cmp.Diff(want, r.Addrs()); diff != "" {
		t.Errorf("ListenDNS(:%s) with the port held on 127.0.0.53: addresses (-want +got)\n%s", port, diff)
	}
	resp := ask(t, "udp", "127.0.0.4:"+port, "_acme-challenge."+base+".", dns.TypeSOA, false)
	if resp.Rcode != dns.RcodeSuccess {
		t.Errorf("query to 127.0.0.4: %s", dns.RcodeToString[resp.Rcode])
	}
}

// A server started again on the same address, as `kazari check` and then the service do, binds it
// at once: Serve returns only after its sockets are released. A miss is a window of microseconds,
// so the test stops and binds many times.
func TestServeReleasesAddress(t *testing.T) {
	for range 200 {
		r := certs.NewResponder(base, certs.ResponderOptions{Addr: "127.0.0.1:0", Logger: slog.New(slog.DiscardHandler)})
		if err := r.Listen(t.Context()); err != nil {
			t.Fatal(err)
		}
		addr := r.Addrs()[0]
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- r.Serve(ctx) }()
		if err := certs.Echo(t.Context(), addr, base); err != nil {
			t.Errorf("Echo(%s) = %v", addr, err)
		}
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve = %v", err)
		}
		l, err := certs.ListenDNS(t.Context(), addr, nil)
		if err != nil {
			t.Fatalf("ListenDNS(%s) once Serve returned: %v", addr, err)
		}
		l.Close()
	}
}

func TestListenDNSTaken(t *testing.T) {
	held, err := certs.ListenDNS(t.Context(), "127.0.0.4:0", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	_, err = certs.ListenDNS(t.Context(), held.Addrs[0], nil)
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("ListenDNS(%s) while held: %v, want EADDRINUSE", held.Addrs[0], err)
	}
	_, port, _ := net.SplitHostPort(held.Addrs[0])
	only := func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("127.0.0.4"), Mask: net.CIDRMask(8, 32)}}, nil
	}
	if _, err = certs.ListenDNS(t.Context(), ":"+port, only); !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("ListenDNS(:%s) with its one address held: %v, want EADDRINUSE", port, err)
	}
}

type recorder struct {
	mu   sync.Mutex
	msgs []string
}

func (h *recorder) Enabled(context.Context, slog.Level) bool { return true }

func (h *recorder) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs = append(h.msgs, r.Message)
	return nil
}

func (h *recorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recorder) WithGroup(string) slog.Handler      { return h }

func (h *recorder) count(msg string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.msgs {
		if m == msg {
			n++
		}
	}
	return n
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
