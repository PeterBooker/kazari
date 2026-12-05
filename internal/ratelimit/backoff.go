package ratelimit

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/instrument"
)

type BackoffOptions struct {
	// Free is how many failures in a row cost nothing.
	Free int
	// Base is the wait after the first failure past Free; each further
	// failure doubles it, up to Max.
	Base, Max time.Duration
	// Forget is how long after its last failure a key starts afresh
	// (default 15 minutes).
	Forget time.Duration
	Now    func() time.Time // nil means time.Now
	// Scope is ScopeIP or ScopeAccount, on the refusals it counts.
	Scope     string
	Telemetry instrument.Providers
}

// Backoff makes guessing slow without locking anyone out: each failure lengthens the next wait, up to Max,
// and a key that stops failing is forgotten. A lockout would let anyone who knows a name keep that person
// out. A nil *Backoff never waits.
type Backoff struct {
	o        BackoffOptions
	rejected metric.Int64Counter

	mu        sync.Mutex
	entries   map[string]*failures
	lastSweep time.Time
}

type failures struct {
	n       int // failures in a row
	pending int // attempts under way
	last    time.Time
}

func NewBackoff(o BackoffOptions) *Backoff {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Forget <= 0 {
		o.Forget = 15 * time.Minute
	}
	o.Scope = instrument.OneOf(o.Scope, ScopeIP, ScopeAccount)
	// The limiters' counter: a refusal for coming too early is a rate limit
	// like theirs.
	return &Backoff{o: o, entries: map[string]*failures{}, rejected: rejectedCounter(o.Telemetry)}
}

// Attempt is one try that Begin admitted. Exactly one of Failed and Done
// ends it.
type Attempt struct {
	b   *Backoff
	key string
}

// Begin returns how long to wait, 0 when the attempt may be made now. Attempts under way count as
// failures until they end, so parallel guesses are held to what one after the other would be. A refusal
// records nothing (see Refused): an attempt that came too early does not extend the wait.
func (b *Backoff) Begin(key string) (Attempt, time.Duration) {
	if b == nil {
		return Attempt{}, 0
	}
	now := b.o.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.entries[key]
	if ok && now.Sub(f.last) >= b.o.Forget && f.pending == 0 {
		delete(b.entries, key)
		ok = false
	}
	if !ok {
		b.makeRoom(now)
		f = &failures{}
		b.entries[key] = f
	}
	if d := f.last.Add(b.delay(f.n)).Sub(now); f.n > 0 && d > 0 {
		return Attempt{}, d
	}
	// With attempts under way that may yet fail, a further one is let in
	// only while the failures so far and those would all still be free.
	if f.pending > 0 && f.n+f.pending >= b.o.Free {
		return Attempt{}, b.o.Base
	}
	f.pending++
	return Attempt{b: b, key: key}, 0
}

// Refused counts a request turned away because Begin said to wait. A caller that asks several Backoffs
// counts it once, with the one that asked for the longest wait.
func (b *Backoff) Refused(ctx context.Context) {
	if b == nil {
		return
	}
	b.rejected.Add(ctx, 1, metric.WithAttributes(
		instrument.Surface.String(instrument.SurfaceFrom(ctx)),
		instrument.RateLimitScope.String(b.o.Scope),
	))
	trace.SpanFromContext(ctx).AddEvent("kazari.rate_limited",
		trace.WithAttributes(instrument.RateLimitScope.String(b.o.Scope)))
}

func (a Attempt) Failed() { a.end(true) }

// Done ends the attempt without counting it: it succeeded, or was never
// judged.
func (a Attempt) Done() { a.end(false) }

func (a Attempt) end(failed bool) {
	b := a.b
	if b == nil {
		return
	}
	now := b.o.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.entries[a.key]
	if !ok {
		// Evicted, or reset by a success, while this attempt ran.
		if !failed {
			return
		}
		b.makeRoom(now)
		f = &failures{pending: 1}
		b.entries[a.key] = f
	}
	f.pending = max(0, f.pending-1)
	switch {
	case failed:
		if f.n > 0 && now.Sub(f.last) >= b.o.Forget {
			f.n = 0
		}
		f.n++
		f.last = now
	case f.n == 0 && f.pending == 0:
		delete(b.entries, a.key)
	}
}

func (b *Backoff) delay(n int) time.Duration {
	over := n - b.o.Free
	if over <= 0 {
		return 0
	}
	d := b.o.Base
	for range over - 1 {
		if d >= b.o.Max {
			break
		}
		d *= 2
	}
	return min(d, b.o.Max)
}

// makeRoom bounds memory as Limiter does: forgotten keys go once a minute
// past sweepAt entries, and at MaxEntries an arbitrary one goes first.
func (b *Backoff) makeRoom(now time.Time) {
	if len(b.entries) > sweepAt && now.Sub(b.lastSweep) >= sweepEvery {
		for k, f := range b.entries {
			if f.pending == 0 && now.Sub(f.last) >= b.o.Forget {
				delete(b.entries, k)
			}
		}
		b.lastSweep = now
	}
	if len(b.entries) >= MaxEntries {
		for k := range b.entries {
			delete(b.entries, k)
			break
		}
	}
}

func WaitText(d time.Duration) string {
	if n := RetryAfter(d); n != "1" {
		return n + " seconds"
	}
	return "a second"
}

func (b *Backoff) Reset(key string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	delete(b.entries, key)
	b.mu.Unlock()
}

func (b *Backoff) Len() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.entries)
}

type Pair struct{ first, second Attempt }

// BeginPair admits an attempt only when both Backoffs do; otherwise it returns the longer wait and counts
// the refusal against the Backoff that asked for it.
func BeginPair(ctx context.Context, first *Backoff, firstKey string, second *Backoff, secondKey string) (Pair, time.Duration) {
	a, wa := first.Begin(firstKey)
	b, wb := second.Begin(secondKey)
	if wa == 0 && wb == 0 {
		return Pair{a, b}, 0
	}
	a.Done()
	b.Done()
	if wa >= wb {
		first.Refused(ctx)
	} else {
		second.Refused(ctx)
	}
	return Pair{}, max(wa, wb)
}

func (p Pair) Failed() { p.first.Failed(); p.second.Failed() }

func (p Pair) Done() { p.first.Done(); p.second.Done() }
