package certs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
)

// DNSListeners are the sockets of listen.dns: TCP and UDP on each address bound.
type DNSListeners struct {
	Packet []net.PacketConn
	Stream []net.Listener
	// Addrs are the addresses bound, each on both protocols.
	Addrs []string
	// PerAddress reports that the wildcard was taken, so each of the host's addresses was bound instead.
	PerAddress bool
	// Skipped are the host's addresses that were taken in that case.
	Skipped []string
}

func (l *DNSListeners) Close() error {
	var errs []error
	for _, p := range l.Packet {
		errs = append(errs, p.Close())
	}
	for _, s := range l.Stream {
		errs = append(errs, s.Close())
	}
	l.Packet, l.Stream = nil, nil
	return errors.Join(errs...)
}

// ListenDNS binds addr on TCP and UDP. An address with a host binds only that. One without, such as
// ":53", binds the wildcard; when another program holds the port on one address, as systemd-resolved
// does on 127.0.0.53, the wildcard is taken, and each global unicast and loopback address of the
// host is bound instead, skipping one that is itself taken. Binding nothing is an error that wraps syscall.EADDRINUSE.
func ListenDNS(ctx context.Context, addr string, localAddrs func() ([]net.Addr, error)) (*DNSListeners, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("certs: listen.dns %q: %w", addr, err)
	}
	l := &DNSListeners{}
	bound, err := l.bind(ctx, addr, host == "")
	if host != "" || !errors.Is(err, syscall.EADDRINUSE) {
		if err != nil {
			return nil, fmt.Errorf("certs: listen dns on %s: %w", addr, err)
		}
		l.Addrs = []string{bound}
		return l, nil
	}

	if localAddrs == nil {
		localAddrs = net.InterfaceAddrs
	}
	ifaddrs, err := localAddrs()
	if err != nil {
		return nil, fmt.Errorf("certs: listen dns on %s: the wildcard is taken and this host's addresses cannot be listed: %w", addr, err)
	}
	l.PerAddress = true
	for _, a := range bindable(ifaddrs) {
		bound, err := l.bind(ctx, net.JoinHostPort(a.String(), port), false)
		switch {
		case err == nil:
			l.Addrs = append(l.Addrs, bound)
			if port == "0" {
				_, port, _ = net.SplitHostPort(bound)
			}
		case errors.Is(err, syscall.EADDRINUSE), errors.Is(err, syscall.EADDRNOTAVAIL):
			l.Skipped = append(l.Skipped, net.JoinHostPort(a.String(), port))
		default:
			l.Close()
			return nil, fmt.Errorf("certs: listen dns on %s: %w", a, err)
		}
	}
	if len(l.Addrs) == 0 {
		return nil, fmt.Errorf("certs: listen dns on %s: the port is taken on every address of this host: %w", addr, syscall.EADDRINUSE)
	}
	return l, nil
}

// bind takes TCP first: a UDP bind with SO_REUSEADDR could share the port with a running server and take its queries.
func (l *DNSListeners) bind(ctx context.Context, addr string, wildcard bool) (string, error) {
	tcp, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	// The same port on UDP, which matters when addr asks for any port.
	udpAddr := tcp.Addr().String()
	lc := net.ListenConfig{}
	if wildcard {
		// systemd-resolved sets SO_REUSEADDR on its sockets, and the wildcard can then share the port only if it does too.
		lc.Control = reuseAddr
	}
	udp, err := lc.ListenPacket(ctx, "udp", udpAddr)
	if err != nil {
		tcp.Close()
		return "", err
	}
	l.Stream = append(l.Stream, tcp)
	l.Packet = append(l.Packet, udp)
	return udpAddr, nil
}

func bindable(addrs []net.Addr) []netip.Addr {
	var out []netip.Addr
	seen := map[netip.Addr]bool{}
	for _, a := range addrs {
		p, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(p.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if (ip.IsGlobalUnicast() || ip.IsLoopback()) && !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out
}
