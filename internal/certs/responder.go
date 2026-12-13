package certs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/mholt/acmez/v3"
	"github.com/mholt/acmez/v3/acme"
	"github.com/miekg/dns"
	"golang.org/x/net/netutil"
	"golang.org/x/time/rate"
)

// SelfProvider is the tls.dns_provider value that answers the DNS-01 challenge from this server, on listen.dns,
// for the zone _acme-challenge.<base domain> that one NS record delegates to it.
const SelfProvider = "self"

const challengeLabel = "_acme-challenge"

// Limits of the responder, which listens on a public UDP port.
const (
	maxChallengeValues = 4
	maxEchoLabel       = 32
	sourceRate         = rate.Limit(20) // queries per second from one address, or one IPv6 /64
	sourceBurst        = 40
	maxSources         = 4096
	maxTCPConns        = 32
	maxTCPQueries      = 16
	tcpReadTimeout     = 2 * time.Second
	// maxAnswerBytes bounds every answer, so one carries little more than its question.
	maxAnswerBytes = 512
	ednsUDPSize    = 1232
	nsTTL          = 300
)

type ResponderOptions struct {
	// Addr is listen.dns, as ListenDNS binds it.
	Addr   string
	Logger *slog.Logger // nil means slog.Default()
	// LocalAddrs lists this host's addresses; nil means net.InterfaceAddrs.
	LocalAddrs func() ([]net.Addr, error)
	// Delegation is for Wait's check of the NS record.
	Delegation DelegationOptions
	Now        func() time.Time // nil means time.Now
}

// Responder is an authoritative nameserver for _acme-challenge.<base domain> alone. It serves the
// key authorizations of the orders in flight, and an echo name for kazari check, and holds nothing
// on disk. It is an acmez.Solver for DNS-01, and its Wait checks the delegation before the CA is asked.
type Responder struct {
	base   string
	zone   string // lower case, with trailing dot
	opts   ResponderOptions
	log    *slog.Logger
	limits *sourceLimiter

	mu     sync.Mutex
	values map[string]int // key authorization -> challenges presenting it
	ln     *DNSListeners
}

var (
	_ acmez.Solver = (*Responder)(nil)
	_ acmez.Waiter = (*Responder)(nil)
)

func NewResponder(base string, opts ResponderOptions) *Responder {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.LocalAddrs == nil {
		opts.LocalAddrs = net.InterfaceAddrs
	}
	if opts.Delegation.LocalAddrs == nil {
		opts.Delegation.LocalAddrs = opts.LocalAddrs
	}
	return &Responder{
		base:   strings.ToLower(strings.TrimSuffix(base, ".")),
		zone:   ChallengeZone(base),
		opts:   opts,
		log:    opts.Logger.With("component", "dns responder"),
		limits: &sourceLimiter{now: opts.Now, m: map[netip.Prefix]*rate.Limiter{}},
		values: map[string]int{},
	}
}

// ChallengeZone is the name the NS record delegates: _acme-challenge.<base>., lower case.
func ChallengeZone(base string) string {
	return dns.CanonicalName(challengeLabel + "." + strings.TrimSuffix(base, "."))
}

// Listen binds ResponderOptions.Addr; Serve then answers on it.
func (r *Responder) Listen(ctx context.Context) error {
	ln, err := ListenDNS(ctx, r.opts.Addr, r.opts.LocalAddrs)
	if err != nil {
		return err
	}
	for _, s := range ln.Skipped {
		r.log.WarnContext(ctx, "dns responder not listening on an address that is taken or not ready", "address", s,
			"next", "set listen.dns to the address the NS record's target resolves to")
	}
	r.mu.Lock()
	r.ln = ln
	r.mu.Unlock()
	return nil
}

// Addrs are the bound addresses, after Listen.
func (r *Responder) Addrs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ln == nil {
		return nil
	}
	return r.ln.Addrs
}

// Serve answers on the sockets Listen bound until ctx is done, then closes them.
func (r *Responder) Serve(ctx context.Context) error {
	r.mu.Lock()
	ln := r.ln
	r.mu.Unlock()
	if ln == nil {
		return errors.New("certs: dns responder: Serve before Listen")
	}
	var servers []*dns.Server
	for _, pc := range ln.Packet {
		servers = append(servers, &dns.Server{PacketConn: pc, Handler: r, MsgAcceptFunc: acceptQuery})
	}
	for _, l := range ln.Stream {
		servers = append(servers, &dns.Server{Listener: netutil.LimitListener(l, maxTCPConns), Handler: r, MsgAcceptFunc: acceptQuery,
			ReadTimeout: tcpReadTimeout, MaxTCPQueries: maxTCPQueries,
			IdleTimeout: func() time.Duration { return tcpReadTimeout }})
	}
	exited := make(chan error, len(servers))
	var running []*serving
	for _, s := range servers {
		started := make(chan struct{})
		s.NotifyStartedFunc = func() { close(started) }
		sv := &serving{server: s, done: make(chan struct{})}
		go func() {
			sv.err = s.ActivateAndServe()
			close(sv.done)
			exited <- sv.err
		}()
		// Shutting down a server that has not started fails, and it would then serve on.
		select {
		case <-started:
			running = append(running, sv)
		case <-sv.done:
			stopDNS(running, ln)
			return fmt.Errorf("certs: dns responder: %w", sv.err)
		}
	}
	var err error
	select {
	case <-ctx.Done():
	case err = <-exited:
		if err != nil {
			err = fmt.Errorf("certs: dns responder: %w", err)
		}
	}
	stopDNS(running, ln)
	return err
}

// serving is a server Serve started; err is what it returned, once done is closed.
type serving struct {
	server *dns.Server
	done   chan struct{}
	err    error
}

// stopDNS returns once every socket is released, so that the address can be bound again at
// once. Each server closes its socket as it returns, and a second Close of a socket returns
// without waiting for the first, so ln.Close alone could return while a server still held it.
func stopDNS(running []*serving, ln *DNSListeners) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, s := range running {
		s.server.ShutdownContext(ctx)
	}
	for _, s := range running {
		<-s.done
	}
	ln.Close()
}

// Present returns quickly: the record is served as soon as it is held.
func (r *Responder) Present(_ context.Context, chal acme.Challenge) error {
	if err := r.inZone(chal); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	total := 0
	for _, n := range r.values {
		total += n
	}
	if total >= maxChallengeValues {
		return fmt.Errorf("certs: dns responder: %d challenges in flight already", total)
	}
	r.values[chal.DNS01KeyAuthorization()]++
	return nil
}

func (r *Responder) CleanUp(_ context.Context, chal acme.Challenge) error {
	if err := r.inZone(chal); err != nil {
		return err
	}
	v := chal.DNS01KeyAuthorization()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.values[v] <= 1 {
		delete(r.values, v)
	} else {
		r.values[v]--
	}
	return nil
}

// Wait fails the order on this host, not at the CA, when the delegation is missing or the
// resolvers cannot reach this server, since the CA allows only a few failed validations an hour.
func (r *Responder) Wait(ctx context.Context, chal acme.Challenge) error {
	_, err := CheckDelegation(ctx, r.base, dns.Fqdn(chal.DNS01TXTRecordName()), chal.DNS01KeyAuthorization(), r.opts.Delegation)
	if errors.Is(err, ErrNotResolved) {
		// The CA's resolvers may not remember the missing record as the system's do.
		r.log.WarnContext(ctx, "the resolvers did not find the challenge record; asking the CA anyway", "err", err)
		return nil
	}
	return err
}

func (r *Responder) inZone(chal acme.Challenge) error {
	if name := dns.CanonicalName(chal.DNS01TXTRecordName()); name != r.zone {
		return fmt.Errorf("certs: dns responder: %s is outside its zone %s", name, r.zone)
	}
	return nil
}

// acceptQuery drops what miekg/dns would otherwise answer before ServeDNS, past the rate limit:
// responses, other opcodes, and messages with more than one question or with records.
func acceptQuery(h dns.Header) dns.MsgAcceptAction {
	opcode := int(h.Bits>>11) & 0xF
	if h.Bits&(1<<15) != 0 || opcode != dns.OpcodeQuery || h.Qdcount != 1 || h.Ancount > 0 || h.Nscount > 0 || h.Arcount > 2 {
		return dns.MsgIgnore
	}
	return dns.MsgAccept
}

func (r *Responder) ServeDNS(w dns.ResponseWriter, req *dns.Msg) {
	src := addrPort(w.RemoteAddr())
	if !r.limits.allow(src.Addr()) {
		return
	}
	resp, challenge := r.answer(req)
	if resp == nil {
		return
	}
	if challenge {
		r.log.Info("challenge record served", "source", src.String())
	}
	w.WriteMsg(resp)
}

// answer is the reply to req, nil for none; challenge reports that it carries a key authorization.
func (r *Responder) answer(req *dns.Msg) (resp *dns.Msg, challenge bool) {
	if req == nil || req.Response {
		return nil, false
	}
	m := new(dns.Msg)
	m.SetRcode(req, dns.RcodeSuccess)
	if req.IsEdns0() != nil {
		m.SetEdns0(ednsUDPSize, false)
	}
	if req.Opcode != dns.OpcodeQuery {
		m.Rcode = dns.RcodeNotImplemented
		m.Question = nil
		return m, false
	}
	if len(req.Question) != 1 {
		m.Rcode = dns.RcodeFormatError
		m.Question = nil
		return m, false
	}
	q := req.Question[0]
	name := dns.CanonicalName(q.Name)
	switch {
	case q.Qclass != dns.ClassINET:
		m.Rcode = dns.RcodeNotImplemented
		return m, false
	case !dns.IsSubDomain(r.zone, name), q.Qtype == dns.TypeAXFR, q.Qtype == dns.TypeIXFR:
		m.Rcode = dns.RcodeRefused
		return m, false
	}
	m.Authoritative = true
	soa := r.soa()
	switch name {
	case r.zone:
		switch q.Qtype {
		case dns.TypeTXT:
			r.mu.Lock()
			for v := range r.values {
				m.Answer = append(m.Answer, txt(q.Name, v))
			}
			r.mu.Unlock()
		case dns.TypeSOA:
			m.Answer = append(m.Answer, soa)
		case dns.TypeNS:
			m.Answer = append(m.Answer, &dns.NS{Hdr: dns.RR_Header{Name: r.zone, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: nsTTL},
				Ns: dns.Fqdn(r.base)})
		}
	case checkLabel + "." + r.zone:
		// An empty non-terminal: NXDOMAIN here would hide every echo name beneath it (RFC 8020).
	default:
		label, rest, _ := strings.Cut(name, ".")
		if rest != checkLabel+"."+r.zone || !isEchoLabel(label) {
			m.Rcode = dns.RcodeNameError
			m.Ns = append(m.Ns, soa)
			return m, false
		}
		if q.Qtype == dns.TypeTXT {
			m.Answer = append(m.Answer, txt(q.Name, label))
		}
	}
	if len(m.Answer) == 0 {
		m.Ns = append(m.Ns, soa)
	}
	m.Truncate(maxAnswerBytes)
	return m, name == r.zone && q.Qtype == dns.TypeTXT && len(m.Answer) > 0
}

func (r *Responder) soa() *dns.SOA {
	// Negative answers last a second, so a resolver does not remember that a record was missing.
	return &dns.SOA{
		Hdr: dns.RR_Header{Name: r.zone, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 1},
		Ns:  dns.Fqdn(r.base), Mbox: "hostmaster." + dns.Fqdn(r.base),
		Serial: 1, Refresh: 3600, Retry: 600, Expire: 86400, Minttl: 1,
	}
}

func txt(name, value string) *dns.TXT {
	return &dns.TXT{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 1}, Txt: []string{value}}
}

func isEchoLabel(s string) bool {
	if s == "" || len(s) > maxEchoLabel {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func addrPort(a net.Addr) netip.AddrPort {
	switch a := a.(type) {
	case *net.UDPAddr:
		return a.AddrPort()
	case *net.TCPAddr:
		return a.AddrPort()
	}
	return netip.AddrPort{}
}

// sourceLimiter drops queries beyond a rate per source, so the port is of little use for reflecting traffic.
type sourceLimiter struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[netip.Prefix]*rate.Limiter
}

func (s *sourceLimiter) allow(a netip.Addr) bool {
	a = a.Unmap()
	bits := 32
	if a.Is6() {
		bits = 64
	}
	key, _ := a.Prefix(bits)
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.m[key]
	if l == nil {
		if len(s.m) >= maxSources {
			clear(s.m)
		}
		l = rate.NewLimiter(sourceRate, sourceBurst)
		s.m[key] = l
	}
	return l.AllowN(s.now(), 1)
}
