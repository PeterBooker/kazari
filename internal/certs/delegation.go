package certs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/miekg/dns"
)

const (
	queryTimeout = 5 * time.Second
	// maxServers bounds the nameservers asked at each step.
	maxServers = 4
)

// DelegationOptions say where the checks of the delegation ask.
type DelegationOptions struct {
	// Nameservers are recursive resolvers, "host:port"; nil means the system's.
	Nameservers []string
	// Port is where an authoritative nameserver is asked; "" means 53.
	Port string
	// LocalAddrs lists this host's addresses; nil means net.InterfaceAddrs.
	LocalAddrs func() ([]net.Addr, error)
}

var (
	// ErrNoDelegation: the parent zone has no NS record at _acme-challenge.<base>.
	ErrNoDelegation = errors.New("no delegation")
	// ErrUnreachable: the recursive resolvers could not reach the NS record's target.
	ErrUnreachable = errors.New("unreachable")
	// ErrNotResolved: the resolvers reached a nameserver but got no record, which they may have
	// remembered from before the NS record was added.
	ErrNotResolved = errors.New("not resolved")
)

// NotAnsweredError: no address of the NS record's target on this host answered on the port.
type NotAnsweredError struct {
	Target string
	Addrs  []netip.Addr
	Port   string
}

func (e *NotAnsweredError) Error() string {
	shown := make([]string, len(e.Addrs))
	for i, a := range e.Addrs {
		shown[i] = a.String()
	}
	return fmt.Sprintf("certs: %s (%s) is this host, but nothing answers there on port %s: set listen.dns to cover that address",
		e.Target, strings.Join(shown, ", "), e.Port)
}

// CheckDelegation checks that the TXT record name, holding want, can be fetched as the CA fetches
// it. It follows the NS record of _acme-challenge.<base> from the parent zone's own nameservers, so
// no cache is involved, and asks the target directly where it is an address of this host. Then it
// fetches name through the recursive resolvers, which reach the target from outside: only they
// see a closed firewall, or a port forwarded through NAT, as the CA does. It returns the resolver
// that answered. Its errors name the record to add or the port to open; one that wraps
// ErrNotResolved may come from a resolver's cache alone.
func CheckDelegation(ctx context.Context, base, name, want string, opts DelegationOptions) (string, error) {
	base = strings.ToLower(strings.TrimSuffix(base, "."))
	zone := ChallengeZone(base)
	port := opts.Port
	if port == "" {
		port = "53"
	}
	resolvers := certmagic.RecursiveNameservers(opts.Nameservers)

	parent, err := findZone(ctx, base, resolvers)
	if err != nil {
		return "", err
	}
	parentNS, err := nameserverAddrs(ctx, parent, resolvers)
	if err != nil {
		return "", err
	}
	targets, err := askDelegation(ctx, zone, parent, parentNS, port)
	if err != nil {
		return "", err
	}
	through, err := askTargets(ctx, targets, name, want, port, resolvers, localAddrs(opts.LocalAddrs))
	if err != nil && !slices.Contains(targets, dns.Fqdn(base)) {
		z := strings.TrimSuffix(zone, ".")
		return "", fmt.Errorf("certs: the NS record at %s names %s, not %s: if that is not this host, change the record to %s NS %s: %w",
			z, strings.Join(trimDots(targets), ", "), base, z, base, err)
	}
	return through, err
}

// CheckResponder is kazari check's test of the responder serving base: CheckDelegation with a
// random name that the responder answers without an order in flight.
func CheckResponder(ctx context.Context, base string, opts DelegationOptions) (string, error) {
	label, name := echoName(base)
	return CheckDelegation(ctx, base, name, label, opts)
}

// Echo asks server ("host:port") for an echo name of base's responder, to tell this server from another program on the port.
func Echo(ctx context.Context, server, base string) error {
	label, name := echoName(base)
	resp, err := query(ctx, server, name, dns.TypeTXT, false)
	if err != nil {
		return err
	}
	if !hasTXT(resp, label) {
		return fmt.Errorf("certs: %s answered %s, not as Kazari's responder", server, dns.RcodeToString[resp.Rcode])
	}
	return nil
}

func echoName(base string) (label, name string) {
	var b [8]byte
	rand.Read(b[:])
	label = hex.EncodeToString(b[:])
	return label, label + "." + checkLabel + "." + ChallengeZone(base)
}

// findZone is the zone that holds base, and so the NS record of its challenge name. It walks up
// the labels, since a name with a CNAME record answers with the SOA of its target's zone.
func findZone(ctx context.Context, base string, resolvers []string) (string, error) {
	var last error
	for name := dns.CanonicalName(base); strings.Count(name, ".") > 1; name = name[strings.Index(name, ".")+1:] {
		resp, err := queryAny(ctx, resolvers, name, dns.TypeSOA, true)
		if err != nil {
			last = err
			continue
		}
		for _, rr := range append(append([]dns.RR{}, resp.Answer...), resp.Ns...) {
			soa, ok := rr.(*dns.SOA)
			if !ok {
				continue
			}
			if owner := dns.CanonicalName(soa.Hdr.Name); dns.IsSubDomain(owner, name) {
				return owner, nil
			}
		}
	}
	if last != nil {
		return "", fmt.Errorf("certs: find the zone of %s: %w", base, last)
	}
	return "", fmt.Errorf("certs: find the zone of %s: the resolvers returned no SOA record for it or a parent", base)
}

func nameserverAddrs(ctx context.Context, zone string, resolvers []string) ([]netip.Addr, error) {
	resp, err := queryAny(ctx, resolvers, zone, dns.TypeNS, true)
	if err != nil {
		return nil, fmt.Errorf("certs: find the nameservers of %s: %w", zone, err)
	}
	var names []string
	for _, rr := range resp.Answer {
		if ns, ok := rr.(*dns.NS); ok {
			names = append(names, dns.CanonicalName(ns.Ns))
		}
	}
	if len(names) > maxServers {
		names = names[:maxServers]
	}
	addrs := hostAddrs(ctx, names, resolvers)
	if len(addrs) == 0 {
		return nil, fmt.Errorf("certs: find the nameservers of %s: none of %s resolves", zone, strings.Join(names, ", "))
	}
	return addrs, nil
}

// askDelegation returns the targets of the NS record at zone, as the parent's nameservers give them.
func askDelegation(ctx context.Context, zone, parent string, servers []netip.Addr, port string) ([]string, error) {
	var errs []error
	for _, s := range servers {
		resp, err := query(ctx, net.JoinHostPort(s.String(), port), zone, dns.TypeNS, false)
		if err == nil && resp.Rcode != dns.RcodeSuccess && resp.Rcode != dns.RcodeNameError {
			err = fmt.Errorf("%s answered %s", s, dns.RcodeToString[resp.Rcode])
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var targets []string
		for _, rr := range append(append([]dns.RR{}, resp.Answer...), resp.Ns...) {
			if ns, ok := rr.(*dns.NS); ok && dns.CanonicalName(ns.Hdr.Name) == zone {
				targets = append(targets, dns.CanonicalName(ns.Ns))
			}
		}
		if len(targets) == 0 {
			z, base := strings.TrimSuffix(zone, "."), strings.TrimPrefix(strings.TrimSuffix(zone, "."), challengeLabel+".")
			return nil, fmt.Errorf("certs: %w: zone %s has no NS record at %s: add %s NS %s", ErrNoDelegation,
				strings.TrimSuffix(parent, "."), z, z, base)
		}
		slices.Sort(targets)
		return slices.Compact(targets), nil
	}
	return nil, fmt.Errorf("certs: the nameservers of %s did not answer: %w", strings.TrimSuffix(parent, "."), errors.Join(errs...))
}

// askTargets asks the targets' addresses on this host directly, where no firewall stands between,
// and then the recursive resolvers.
func askTargets(ctx context.Context, targets []string, name, want, port string, resolvers []string, local map[netip.Addr]bool) (string, error) {
	if len(targets) > maxServers {
		targets = targets[:maxServers]
	}
	addrs := hostAddrs(ctx, targets, resolvers)
	if len(addrs) == 0 {
		return "", fmt.Errorf("certs: %s does not resolve: add an A or AAAA record for it", strings.Join(trimDots(targets), ", "))
	}
	var silent []netip.Addr
	for _, a := range addrs {
		if !local[a] {
			// Behind NAT a host often cannot reach its own public address, and a router may answer there itself.
			continue
		}
		resp, err := query(ctx, net.JoinHostPort(a.String(), port), name, dns.TypeTXT, false)
		if err != nil {
			silent = append(silent, a)
			continue
		}
		if !hasTXT(resp, want) {
			return "", fmt.Errorf("certs: %s answered on port %s, but not with this server's record (%s): another program "+
				"answers there; stop it, or set listen.dns to the address the NS record's target resolves to",
				a, port, dns.RcodeToString[resp.Rcode])
		}
	}
	if len(silent) > 0 {
		return "", &NotAnsweredError{Target: strings.Join(trimDots(targets), ", "), Addrs: silent, Port: port}
	}
	return resolve(ctx, resolvers, name, want)
}

func resolve(ctx context.Context, resolvers []string, name, want string) (string, error) {
	var errs []error
	reached := false
	for _, r := range resolvers {
		resp, err := query(ctx, r, name, dns.TypeTXT, true)
		switch {
		case err != nil:
			errs = append(errs, err)
		case hasTXT(resp, want):
			return r, nil
		case resp.Rcode == dns.RcodeSuccess || resp.Rcode == dns.RcodeNameError:
			reached = true
			errs = append(errs, fmt.Errorf("%s answered %s", r, dns.RcodeToString[resp.Rcode]))
		default:
			errs = append(errs, fmt.Errorf("%s answered %s", r, dns.RcodeToString[resp.Rcode]))
		}
	}
	n, rs := strings.TrimSuffix(name, "."), strings.Join(resolvers, ", ")
	if reached {
		return "", fmt.Errorf("certs: %w: the resolvers %s found no record at %s; a resolver may remember for up to an hour "+
			"that it was missing, from before the NS record was added (%w)", ErrNotResolved, rs, n, errors.Join(errs...))
	}
	return "", fmt.Errorf("certs: %w: the resolvers %s could not reach this server for %s: allow 53/udp and 53/tcp from anywhere "+
		"through every firewall in front of it, the cloud provider's included (%w)", ErrUnreachable, rs, n, errors.Join(errs...))
}

func localAddrs(list func() ([]net.Addr, error)) map[netip.Addr]bool {
	if list == nil {
		list = net.InterfaceAddrs
	}
	out := map[netip.Addr]bool{}
	addrs, err := list()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		if p, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(p.IP); ok {
				out[ip.Unmap()] = true
			}
		}
	}
	return out
}

func hostAddrs(ctx context.Context, names, resolvers []string) []netip.Addr {
	var out []netip.Addr
	for _, n := range names {
		for _, t := range []uint16{dns.TypeA, dns.TypeAAAA} {
			resp, err := queryAny(ctx, resolvers, n, t, true)
			if err != nil {
				continue
			}
			for _, rr := range resp.Answer {
				var ip net.IP
				switch rr := rr.(type) {
				case *dns.A:
					ip = rr.A
				case *dns.AAAA:
					ip = rr.AAAA
				}
				if a, ok := netip.AddrFromSlice(ip); ok && !slices.Contains(out, a.Unmap()) {
					out = append(out, a.Unmap())
				}
			}
		}
	}
	return out
}

func hasTXT(resp *dns.Msg, want string) bool {
	for _, rr := range resp.Answer {
		if t, ok := rr.(*dns.TXT); ok && strings.Join(t.Txt, "") == want {
			return true
		}
	}
	return false
}

func queryAny(ctx context.Context, servers []string, name string, qtype uint16, recursive bool) (*dns.Msg, error) {
	var errs []error
	for _, s := range servers {
		resp, err := query(ctx, s, name, qtype, recursive)
		if err == nil && resp.Rcode != dns.RcodeServerFailure && resp.Rcode != dns.RcodeRefused {
			return resp, nil
		}
		if err == nil {
			err = fmt.Errorf("%s answered %s", s, dns.RcodeToString[resp.Rcode])
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func query(ctx context.Context, server, name string, qtype uint16, recursive bool) (*dns.Msg, error) {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	m.RecursionDesired = recursive
	m.SetEdns0(ednsUDPSize, false)
	c := &dns.Client{Timeout: queryTimeout}
	resp, _, err := c.ExchangeContext(ctx, m, server)
	if err == nil && resp.Truncated {
		c.Net = "tcp"
		resp, _, err = c.ExchangeContext(ctx, m, server)
	}
	if err != nil {
		return nil, fmt.Errorf("ask %s for %s %s: %w", server, strings.TrimSuffix(name, "."), dns.TypeToString[qtype], err)
	}
	return resp, nil
}

func trimDots(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = strings.TrimSuffix(n, ".")
	}
	return out
}
