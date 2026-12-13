package certs

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/libdns/libdns"
)

// maxNameHold bounds how long a record name stays held when DeleteRecords never comes, as when
// CertMagic gives up on an AppendRecords that returned no record: past the propagation wait and
// the CA's validation, so a live challenge keeps its name.
const maxNameHold = 15 * time.Minute

// oneByName holds a record name from AppendRecords until DeleteRecords, for providers that keep
// one TXT value per name (duckdns) or delete every record at it (porkbun, ionos). The base domain
// and its wildcard are separate orders, solved at once, that both answer at _acme-challenge.<base>,
// so without it one order's record overwrites the other's, or its cleanup deletes the other's.
type oneByName struct {
	certmagic.DNSProvider
	mu   sync.Mutex
	held map[string]*nameHold
}

type nameHold struct {
	released chan struct{}
	timer    *time.Timer
}

func newOneByName(p certmagic.DNSProvider) *oneByName {
	return &oneByName{DNSProvider: p, held: map[string]*nameHold{}}
}

func (o *oneByName) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	names := recordNames(zone, recs)
	for i, name := range names {
		if err := o.acquire(ctx, name); err != nil {
			o.release(names[:i]...)
			return nil, err
		}
	}
	out, err := o.DNSProvider.AppendRecords(ctx, zone, recs)
	if err != nil {
		o.release(names...)
	}
	return out, err
}

func (o *oneByName) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	defer o.release(recordNames(zone, recs)...)
	return o.DNSProvider.DeleteRecords(ctx, zone, recs)
}

// recordNames is sorted, so two calls holding several names take them in one order.
func recordNames(zone string, recs []libdns.Record) []string {
	names := make([]string, 0, len(recs))
	for _, r := range recs {
		names = append(names, libdns.AbsoluteName(r.RR().Name, zone))
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (o *oneByName) acquire(ctx context.Context, name string) error {
	for {
		o.mu.Lock()
		h := o.held[name]
		if h == nil {
			h = &nameHold{released: make(chan struct{})}
			h.timer = time.AfterFunc(maxNameHold, func() { o.drop(name, h) })
			o.held[name] = h
			o.mu.Unlock()
			return nil
		}
		o.mu.Unlock()
		select {
		case <-h.released:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (o *oneByName) release(names ...string) {
	for _, name := range names {
		o.mu.Lock()
		h := o.held[name]
		o.mu.Unlock()
		if h != nil {
			o.drop(name, h)
		}
	}
}

// drop ends h only while it is still the hold on name, so a late timer leaves a newer hold alone.
func (o *oneByName) drop(name string, h *nameHold) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.held[name] != h {
		return
	}
	delete(o.held, name)
	h.timer.Stop()
	close(h.released)
}
