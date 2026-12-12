package certs

import (
	"context"
	"errors"

	"github.com/caddyserver/certmagic"
	"github.com/libdns/libdns"
)

// maxProviderCalls bounds the calls into a contextBound provider still running, those whose
// caller has gone included: above the two orders and a kazari check that may run at once.
const maxProviderCalls = 8

var errProviderBusy = errors.New("certs: dns provider: earlier calls to the provider's API have not returned; retry later")

// contextBound returns when the context ends, for porkbun, whose client ignores the context and
// has no timeout: a stalled API call would otherwise hold kazari check, the readiness check or an
// order for good. The call itself goes on in its goroutine until the API answers or the connection
// drops, so at most maxProviderCalls run, and a call past them fails at once.
type contextBound struct {
	certmagic.DNSProvider
	calls chan struct{}
}

func newContextBound(p certmagic.DNSProvider) contextBound {
	return contextBound{DNSProvider: p, calls: make(chan struct{}, maxProviderCalls)}
}

func (c contextBound) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	return c.call(ctx, func() ([]libdns.Record, error) { return c.DNSProvider.AppendRecords(ctx, zone, recs) })
}

func (c contextBound) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	return c.call(ctx, func() ([]libdns.Record, error) { return c.DNSProvider.DeleteRecords(ctx, zone, recs) })
}

func (c contextBound) call(ctx context.Context, f func() ([]libdns.Record, error)) ([]libdns.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case c.calls <- struct{}{}:
	default:
		return nil, errProviderBusy
	}
	type result struct {
		recs []libdns.Record
		err  error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-c.calls }()
		recs, err := f()
		done <- result{recs, err}
	}()
	select {
	case r := <-done:
		return r.recs, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
