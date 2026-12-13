package certs_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/libdns/libdns"

	"github.com/PeterBooker/kazari/internal/certs"
)

// stalled is a provider like porkbun's on a stalled connection: it ignores the context and returns only when released.
type stalled struct{ release chan struct{} }

func (s stalled) AppendRecords(_ context.Context, _ string, recs []libdns.Record) ([]libdns.Record, error) {
	<-s.release
	return recs, nil
}

func (s stalled) DeleteRecords(_ context.Context, _ string, recs []libdns.Record) ([]libdns.Record, error) {
	<-s.release
	return recs, nil
}

func TestContextBoundReturnsWithTheContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := stalled{release: make(chan struct{})}
		defer close(s.release)
		p := certs.ContextBound(s)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		start := time.Now()
		if _, err := p.AppendRecords(ctx, testZone, acmeTXT("base")); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("AppendRecords on a stalled provider = %v, want context.DeadlineExceeded", err)
		}
		if _, err := p.DeleteRecords(ctx, testZone, acmeTXT("base")); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("DeleteRecords after the deadline = %v, want context.DeadlineExceeded", err)
		}
		if got := time.Since(start); got != time.Minute {
			t.Errorf("returned after %v, want 1m0s", got)
		}
	})
}

func TestContextBoundBoundsStalledCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := stalled{release: make(chan struct{})}
		p := certs.ContextBound(s)
		for range certs.MaxProviderCalls {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			if _, err := p.AppendRecords(ctx, testZone, acmeTXT("base")); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("AppendRecords = %v, want context.DeadlineExceeded", err)
			}
			cancel()
		}
		if _, err := p.AppendRecords(t.Context(), testZone, acmeTXT("base")); !errors.Is(err, certs.ErrProviderBusy) {
			t.Errorf("AppendRecords with %d calls stalled = %v, want ErrProviderBusy", certs.MaxProviderCalls, err)
		}

		close(s.release)
		synctest.Wait()
		if _, err := p.AppendRecords(t.Context(), testZone, acmeTXT("base")); err != nil {
			t.Errorf("AppendRecords once the stalled calls returned = %v, want nil", err)
		}
	})
}
