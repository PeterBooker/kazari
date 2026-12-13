// Package certstest stands in for the DNS that a check of the challenge's delegation walks: one
// nameserver on loopback that is both the recursive resolver and the parent zone's nameserver.
package certstest

import (
	"maps"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// World serves the zone example.test, which holds the base domain, with its nameserver
// ns1.example.test at 127.0.0.1 and the base domain at 127.0.0.2.
//
// Port is free on 127.0.0.1 only, and the responder under test binds it on 127.0.0.2 later.
// Test binaries run at once, so no other test may bind 127.0.0.2 on a port it did not
// get from a World.
type World struct {
	// Addr is the nameserver's address, Port its port, which a responder under test shares.
	Addr, Port string
	zone       string

	mu      sync.Mutex
	hosts   map[string]string
	cnames  map[string]string
	ns      string
	forward string
}

func NewWorld(t testing.TB, base string) *World {
	t.Helper()
	pc, err := new(net.ListenConfig).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base = dns.CanonicalName(base)
	w := &World{Addr: pc.LocalAddr().String(), zone: "_acme-challenge." + base,
		hosts: map[string]string{"ns1.example.test.": "127.0.0.1", base: "127.0.0.2"}, cnames: map[string]string{}}
	_, w.Port, _ = net.SplitHostPort(w.Addr)
	started := make(chan struct{})
	srv := &dns.Server{PacketConn: pc, Handler: w, NotifyStartedFunc: func() { close(started) }}
	done := make(chan error, 1)
	go func() { done <- srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() {
		srv.Shutdown()
		<-done
	})
	return w
}

// Delegate sets the NS record's target at _acme-challenge.<base>; "" removes it.
func (w *World) Delegate(target string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ns = dns.Fqdn(target)
	if target == "" {
		w.ns = ""
	}
}

// Host sets the A record of name.
func (w *World) Host(name, ip string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hosts[dns.CanonicalName(name)] = ip
}

// Alias gives name a CNAME record pointing at target, in another zone.
func (w *World) Alias(name, target string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cnames[dns.CanonicalName(name)] = dns.CanonicalName(target)
}

// Forward sends the resolver's queries for the challenge zone to addr, as a resolver on the
// internet would reach the responder; "" answers them SERVFAIL, as when port 53 is closed.
func (w *World) Forward(addr string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.forward = addr
}

func (w *World) ServeDNS(rw dns.ResponseWriter, req *dns.Msg) {
	w.mu.Lock()
	ns, forward, hosts, cnames := w.ns, w.forward, maps.Clone(w.hosts), maps.Clone(w.cnames)
	w.mu.Unlock()
	m := new(dns.Msg)
	m.SetReply(req)
	q := req.Question[0]
	name := dns.CanonicalName(q.Name)
	soa := &dns.SOA{Hdr: dns.RR_Header{Name: "example.test.", Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 60},
		Ns: "ns1.example.test.", Mbox: "h.example.test.", Minttl: 60}
	switch {
	case dns.IsSubDomain(w.zone, name) && req.RecursionDesired:
		if forward == "" {
			m.Rcode = dns.RcodeServerFailure
			break
		}
		fwd := req.Copy()
		fwd.RecursionDesired = false
		resp, _, err := (&dns.Client{Timeout: 2 * time.Second}).Exchange(fwd, forward)
		if err != nil {
			m.Rcode = dns.RcodeServerFailure
			break
		}
		resp.Id = req.Id
		m = resp
	case dns.IsSubDomain(w.zone, name):
		if ns == "" {
			m.Authoritative = true
			m.Rcode = dns.RcodeNameError
			m.Ns = []dns.RR{soa}
			break
		}
		m.Ns = []dns.RR{&dns.NS{Hdr: dns.RR_Header{Name: w.zone, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 60}, Ns: ns}}
	case cnames[name] != "" && req.RecursionDesired && q.Qtype != dns.TypeA:
		// As a resolver follows the alias: the SOA it returns is the target zone's; an A query gets the address, as if the target had it.
		m.Answer = []dns.RR{&dns.CNAME{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 60}, Target: cnames[name]}}
		m.Ns = []dns.RR{&dns.SOA{Hdr: dns.RR_Header{Name: "elsewhere.test.", Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 60},
			Ns: "ns.elsewhere.test.", Mbox: "h.elsewhere.test.", Minttl: 60}}
	case name == "example.test." && q.Qtype == dns.TypeNS:
		m.Answer = []dns.RR{&dns.NS{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 60}, Ns: "ns1.example.test."}}
	case q.Qtype == dns.TypeSOA && strings.HasSuffix(name, ".example.test."):
		m.Ns = []dns.RR{soa}
	case q.Qtype == dns.TypeA && hosts[name] != "":
		m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP(hosts[name])}}
	default:
		m.Ns = []dns.RR{soa}
	}
	rw.WriteMsg(m)
}

// Stub is another program on a DNS port, answering everything with rcode, such as dns.RcodeRefused,
// or as a resolver that remembers a missing record, dns.RcodeNameError; it returns its address.
func Stub(t testing.TB, addr string, rcode int) string {
	t.Helper()
	pc, err := new(net.ListenConfig).ListenPacket(t.Context(), "udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	srv := &dns.Server{PacketConn: pc, NotifyStartedFunc: func() { close(started) },
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
			m := new(dns.Msg)
			m.SetRcode(req, rcode)
			w.WriteMsg(m)
		})}
	done := make(chan error, 1)
	go func() { done <- srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() {
		srv.Shutdown()
		<-done
	})
	return pc.LocalAddr().String()
}
