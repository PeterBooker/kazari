package certs_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/google/go-cmp/cmp"
	"github.com/libdns/libdns"

	"github.com/PeterBooker/kazari/internal/certs"
)

const testZone = "example.com."

// byName is a provider like porkbun's or ionos's: DeleteRecords removes every TXT at the name.
type byName struct {
	mu      sync.Mutex
	txt     map[string][]string
	appends int
	failing bool
}

func (b *byName) AppendRecords(_ context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.appends++
	if b.failing {
		return nil, errors.New("HTTP 500")
	}
	if b.txt == nil {
		b.txt = map[string][]string{}
	}
	for _, r := range recs {
		name := libdns.AbsoluteName(r.RR().Name, zone)
		b.txt[name] = append(b.txt[name], r.RR().Data)
	}
	return recs, nil
}

func (b *byName) DeleteRecords(_ context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range recs {
		delete(b.txt, libdns.AbsoluteName(r.RR().Name, zone))
	}
	return recs, nil
}

func (b *byName) values(name string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.txt[name])
}

func acmeTXT(value string) []libdns.Record {
	return []libdns.Record{libdns.TXT{Name: "_acme-challenge.art", Text: value, TTL: time.Minute}}
}

const acmeName = "_acme-challenge.art.example.com."

func TestOneByNameKeepsTheOtherOrdersRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &byName{}
		p := certs.OneByName(fake)
		if _, err := p.AppendRecords(t.Context(), testZone, acmeTXT("base")); err != nil {
			t.Fatalf("AppendRecords(base): %v", err)
		}
		second := make(chan error, 1)
		go func() {
			_, err := p.AppendRecords(t.Context(), testZone, acmeTXT("wildcard"))
			second <- err
		}()
		synctest.Wait()
		if diff := cmp.Diff([]string{"base"}, fake.values(acmeName)); diff != "" {
			t.Errorf("TXT while the base order holds the name (-want +got):\n%s", diff)
		}

		if _, err := p.DeleteRecords(t.Context(), testZone, acmeTXT("base")); err != nil {
			t.Fatalf("DeleteRecords(base): %v", err)
		}
		if err := <-second; err != nil {
			t.Fatalf("AppendRecords(wildcard): %v", err)
		}
		if diff := cmp.Diff([]string{"wildcard"}, fake.values(acmeName)); diff != "" {
			t.Errorf("TXT after the base order's cleanup (-want +got):\n%s", diff)
		}
		if _, err := p.DeleteRecords(t.Context(), testZone, acmeTXT("wildcard")); err != nil {
			t.Fatalf("DeleteRecords(wildcard): %v", err)
		}
	})
}

func TestOneByNameOtherNamesDoNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := certs.OneByName(&byName{})
		if _, err := p.AppendRecords(t.Context(), testZone, acmeTXT("base")); err != nil {
			t.Fatal(err)
		}
		other := []libdns.Record{libdns.TXT{Name: "_kazari-check.art", Text: "x"}}
		if _, err := p.AppendRecords(t.Context(), testZone, other); err != nil {
			t.Errorf("AppendRecords(other name) = %v, want nil", err)
		}
	})
}

func TestOneByNameWaitEndsWithTheContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &byName{}
		p := certs.OneByName(fake)
		if _, err := p.AppendRecords(t.Context(), testZone, acmeTXT("base")); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_, err := p.AppendRecords(ctx, testZone, acmeTXT("wildcard"))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("AppendRecords while held = %v, want context.DeadlineExceeded", err)
		}
		if fake.appends != 1 {
			t.Errorf("provider appends = %d, want 1: the waiting call reached the provider", fake.appends)
		}
	})
}

func TestOneByNameReleases(t *testing.T) {
	tests := []struct {
		name  string
		first func(t *testing.T, p certmagic.DNSProvider, fake *byName)
	}{
		{"after a failed append", func(t *testing.T, p certmagic.DNSProvider, fake *byName) {
			t.Helper()
			fake.failing = true
			if _, err := p.AppendRecords(t.Context(), testZone, acmeTXT("base")); err == nil {
				t.Fatal("AppendRecords on a failing provider = nil error")
			}
			fake.failing = false
		}},
		{"when no delete comes", func(t *testing.T, p certmagic.DNSProvider, _ *byName) {
			t.Helper()
			if _, err := p.AppendRecords(t.Context(), testZone, acmeTXT("base")); err != nil {
				t.Fatal(err)
			}
			time.Sleep(certs.MaxNameHold)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake := &byName{}
				p := certs.OneByName(fake)
				tt.first(t, p, fake)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if _, err := p.AppendRecords(ctx, testZone, acmeTXT("wildcard")); err != nil {
					t.Errorf("AppendRecords = %v, want the name free", err)
				}
			})
		})
	}
}
