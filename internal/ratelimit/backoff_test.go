package ratelimit_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/instrument/instrumenttest"
	"github.com/PeterBooker/kazari/internal/ratelimit"
)

func fail(b *ratelimit.Backoff, key string) bool {
	a, wait := b.Begin(key)
	a.Failed()
	return wait == 0
}

func waitFor(b *ratelimit.Backoff, key string) time.Duration {
	a, wait := b.Begin(key)
	a.Done()
	return wait
}

func TestBackoffGrows(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	b := ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: 2, Base: time.Second, Max: 8 * time.Second, Now: func() time.Time { return now }})
	if d := waitFor(b, "ana"); d != 0 {
		t.Fatalf("wait before any failure = %s", d)
	}
	// Two free failures, then 1s, 2s, 4s, 8s and never more.
	for i, want := range []time.Duration{0, 0, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second} {
		if !fail(b, "ana") {
			t.Fatalf("attempt %d was refused once its wait had passed", i+1)
		}
		if got := waitFor(b, "ana"); got != want {
			t.Fatalf("wait after %d failures = %s, want %s", i+1, got, want)
		}
		if got := waitFor(b, "ben"); got != 0 {
			t.Fatalf("wait for another key = %s", got)
		}
		now = now.Add(want)
		if got := waitFor(b, "ana"); got != 0 {
			t.Fatalf("wait once %s have passed = %s", want, got)
		}
	}
}

// An attempt refused for coming too early does not extend the wait.
func TestBackoffRefusalDoesNotExtend(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	b := ratelimit.NewBackoff(ratelimit.BackoffOptions{Base: 10 * time.Second, Max: time.Minute, Now: func() time.Time { return now }})
	fail(b, "ana")
	for range 5 {
		now = now.Add(time.Second)
		if fail(b, "ana") {
			t.Fatal("an early attempt was let in")
		}
	}
	if got := waitFor(b, "ana"); got != 5*time.Second {
		t.Errorf("wait after five early attempts = %s, want 5s", got)
	}
}

// Attempts under way count as failures until they end, so guesses made at
// once get no further than guesses made in turn.
func TestBackoffParallelAttempts(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	b := ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: 3, Base: time.Second, Max: time.Minute, Now: func() time.Time { return now }})
	var admitted []ratelimit.Attempt
	for range 20 {
		if a, wait := b.Begin("ana"); wait == 0 {
			admitted = append(admitted, a)
		}
	}
	if len(admitted) != 3 {
		t.Fatalf("%d parallel attempts admitted, want the 3 free ones", len(admitted))
	}
	for _, a := range admitted {
		a.Failed()
	}
	// The free failures are spent: from here it is one attempt at a time.
	a, wait := b.Begin("ana")
	if wait != 0 {
		t.Fatalf("an attempt after three failures waits %s, want 0: the wait starts with the fourth", wait)
	}
	if _, wait := b.Begin("ana"); wait == 0 {
		t.Error("a second attempt was admitted while one past the free failures was under way")
	}
	a.Failed()
	if got := waitFor(b, "ana"); got != time.Second {
		t.Errorf("wait after the fourth failure = %s, want 1s", got)
	}
	// One that succeeds frees its place and counts for nothing.
	b.Reset("ana")
	ok, _ := b.Begin("ana")
	ok.Done()
	if b.Len() != 0 {
		t.Errorf("Len = %d after an attempt that did not fail, want 0", b.Len())
	}
}

func TestBackoffResetAndForget(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	b := ratelimit.NewBackoff(ratelimit.BackoffOptions{Base: time.Minute, Max: time.Hour, Forget: 10 * time.Minute, Now: func() time.Time { return now }})
	fail(b, "ana")
	b.Reset("ana")
	if d := waitFor(b, "ana"); d != 0 || b.Len() != 0 {
		t.Errorf("after Reset: wait = %s, Len = %d", d, b.Len())
	}

	fail(b, "ana")
	now = now.Add(time.Minute)
	fail(b, "ana")
	now = now.Add(10 * time.Minute)
	fail(b, "ana")
	if got := waitFor(b, "ana"); got != time.Minute {
		t.Errorf("first failure after the key was forgotten waits %s, want the base", got)
	}
	now = now.Add(10 * time.Minute)
	if d := waitFor(b, "ana"); d != 0 || b.Len() != 0 {
		t.Errorf("a forgotten key: wait = %s, Len = %d", d, b.Len())
	}
}

func TestBackoffBounded(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	b := ratelimit.NewBackoff(ratelimit.BackoffOptions{Base: time.Second, Max: time.Minute, Now: func() time.Time { return now }})
	for i := range ratelimit.MaxEntries + 100 {
		fail(b, strconv.Itoa(i))
	}
	if n := b.Len(); n > ratelimit.MaxEntries {
		t.Errorf("Len = %d, want at most %d", n, ratelimit.MaxEntries)
	}
}

func TestBackoffNil(t *testing.T) {
	var b *ratelimit.Backoff
	a, wait := b.Begin("ana")
	a.Failed()
	a.Done()
	b.Reset("ana")
	b.Refused(context.Background())
	if wait != 0 || b.Len() != 0 {
		t.Error("a nil Backoff waits")
	}
	p, wait := ratelimit.BeginPair(context.Background(), nil, "ana", nil, "10.0.0.1")
	p.Failed()
	if wait != 0 {
		t.Error("a pair of nil Backoffs waits")
	}
}

// One refused request is one refusal, counted against the Backoff that
// asked for the longer wait, and marked once on the request's span.
func TestBackoffTelemetry(t *testing.T) {
	rec := instrumenttest.New(t)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	account := ratelimit.NewBackoff(ratelimit.BackoffOptions{Base: time.Minute, Max: time.Hour, Now: clock,
		Scope: ratelimit.ScopeAccount, Telemetry: rec.Providers})
	address := ratelimit.NewBackoff(ratelimit.BackoffOptions{Base: time.Second, Max: time.Hour, Now: clock,
		Scope: ratelimit.ScopeIP, Telemetry: rec.Providers})
	ctx, end := rec.Start("POST /oauth/signin")

	p, wait := ratelimit.BeginPair(ctx, account, "ana", address, "10.0.0.1")
	if wait != 0 {
		t.Fatalf("the first attempt waits %s", wait)
	}
	p.Failed()
	for range 2 {
		if _, wait := ratelimit.BeginPair(ctx, account, "ana", address, "10.0.0.1"); wait != time.Minute {
			t.Fatalf("wait = %s, want the account's minute", wait)
		}
	}
	// Another account from the same address waits for the address alone.
	if _, wait := ratelimit.BeginPair(ctx, account, "ben", address, "10.0.0.1"); wait != time.Second {
		t.Fatalf("wait = %s, want the address's second", wait)
	}
	end()

	rec.Want("kazari.rate_limit.rejected_requests", 2, instrument.RateLimitScope.String(ratelimit.ScopeAccount))
	rec.Want("kazari.rate_limit.rejected_requests", 1, instrument.RateLimitScope.String(ratelimit.ScopeIP))
	span, _ := rec.Span("POST /oauth/signin")
	if ev := span.Events(); len(ev) != 3 || ev[0].Name != "kazari.rate_limited" {
		t.Errorf("span events = %v, want three kazari.rate_limited", ev)
	}
	// A refused pair holds no place on either side.
	now = now.Add(time.Hour)
	if _, wait := ratelimit.BeginPair(ctx, account, "ana", address, "10.0.0.1"); wait != 0 {
		t.Errorf("after the waits have passed: wait = %s", wait)
	}
}

// With a window, failures count from the first for that long, however steadily they keep coming.
func TestBackoffWindow(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	b := ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: 5, Base: time.Second, Max: time.Minute, Window: 10 * time.Minute,
		Now: func() time.Time { return now }})
	for i := range 60 {
		if !fail(b, "ana") {
			t.Fatalf("failure %d, one every three minutes, was refused", i+1)
		}
		if got := waitFor(b, "ana"); got != 0 {
			t.Fatalf("wait after %d failures, one every three minutes = %s, want 0", i+1, got)
		}
		now = now.Add(3 * time.Minute)
	}
	for i := range 6 {
		if !fail(b, "ana") {
			t.Fatalf("failure %d of a burst was refused", i+1)
		}
	}
	if got := waitFor(b, "ana"); got != time.Second {
		t.Errorf("wait after six failures at once = %s, want 1s", got)
	}
	now = now.Add(10*time.Minute - time.Millisecond)
	fail(b, "ana")
	if got := waitFor(b, "ana"); got != 2*time.Second {
		t.Errorf("wait after a seventh failure just inside the window = %s, want 2s", got)
	}
	now = now.Add(time.Millisecond)
	if got := waitFor(b, "ana"); got != 0 {
		t.Errorf("wait once the window is over = %s, want 0", got)
	}
	fail(b, "ana")
	if got := waitFor(b, "ana"); got != 0 {
		t.Errorf("wait after the first failure of a new window = %s, want 0", got)
	}
}

func newGuesses(free, addressFree int, clock func() time.Time, p instrument.Providers) *ratelimit.Guesses {
	address := ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: addressFree, Base: time.Second, Max: time.Minute, Now: clock,
		Scope: ratelimit.ScopeIP, Telemetry: p})
	return ratelimit.NewGuesses(address, ratelimit.GuessOptions{Free: free, NameFree: 30, NameWindow: 15 * time.Minute,
		Base: time.Second, Max: time.Minute, Now: clock, Telemetry: p})
}

func guessWait(g *ratelimit.Guesses, name, address string) time.Duration {
	a, wait := g.Begin(context.Background(), name, address)
	a.Done()
	return wait
}

// An address that keeps failing at a name waits alone, however long it goes on: another address is
// never told to wait for that name.
func TestGuessesFromOneAddress(t *testing.T) {
	for _, tt := range []struct {
		name              string
		free, addressFree int
	}{
		{"three free, ten per address", 3, 10},
		{"five free, five per address", 5, 5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
			now := start
			g := newGuesses(tt.free, tt.addressFree, func() time.Time { return now }, instrument.Providers{})
			ctx := context.Background()
			failures, longest := 0, time.Duration(0)
			for now.Sub(start) < 6*time.Hour {
				a, wait := g.Begin(ctx, "ana", "203.0.113.9")
				if wait > 0 {
					longest = max(longest, wait)
					now = now.Add(wait)
				} else {
					a.Failed()
					failures++
				}
				if got := guessWait(g, "ana", "198.51.100.7"); got != 0 {
					t.Fatalf("after %d failures from 203.0.113.9 in %s, Begin(ana, 198.51.100.7) waits %s, want 0",
						failures, now.Sub(start), got)
				}
			}
			if longest != time.Minute {
				t.Errorf("the longest wait of 203.0.113.9 in %d failures = %s, want 1m", failures, longest)
			}
		})
	}
}

// Failures from many addresses add up for the name: past thirty within fifteen minutes every address
// waits, the ones that never failed too, until the fifteen minutes are over; the right secret does not
// end it.
func TestGuessesFromManyAddresses(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	g := newGuesses(3, 10, func() time.Time { return now }, instrument.Providers{})
	ctx := context.Background()
	const other = "198.51.100.7"
	fail := func(address string) bool {
		a, wait := g.Begin(ctx, "ana", address)
		a.Failed()
		return wait == 0
	}
	addr := func(i int) string { return "203.0.113." + strconv.Itoa(i) }
	for i := range 10 {
		for range 3 {
			if !fail(addr(i)) {
				t.Fatalf("a free failure from %s was refused", addr(i))
			}
		}
	}
	if got := guessWait(g, "ana", other); got != 0 {
		t.Fatalf("after 30 failures from 10 addresses, Begin(ana, %s) waits %s, want 0", other, got)
	}
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute} {
		if !fail(addr(10 + i)) {
			t.Fatalf("failure %d, from an address that had not failed, was refused once the wait had passed", 31+i)
		}
		if got := guessWait(g, "ana", other); got != want {
			t.Errorf("after %d failures from %d addresses, Begin(ana, %s) waits %s, want %s", 31+i, 11+i, other, got, want)
		}
		if got := guessWait(g, "ben", other); got != 0 {
			t.Errorf("Begin(ben, %s) waits %s for the failures at ana, want 0", other, got)
		}
		now = now.Add(want)
	}
	// The waits so far add up to 3m3s since the first failure.
	fail(addr(20))
	now = now.Add(11*time.Minute + 57*time.Second - time.Millisecond)
	if got := guessWait(g, "ana", other); got != 0 {
		t.Errorf("with the last wait over, Begin(ana, %s) waits %s, want 0", other, got)
	}
	fail(addr(21))
	if got := guessWait(g, "ana", other); got != time.Minute {
		t.Errorf("after a failure just inside the fifteen minutes, Begin(ana, %s) waits %s, want 1m", other, got)
	}
	now = now.Add(time.Millisecond)
	if got := guessWait(g, "ana", other); got != 0 {
		t.Errorf("fifteen minutes after the first failure, Begin(ana, %s) waits %s, want 0", other, got)
	}

	for i := range 10 {
		for range 3 {
			fail(addr(30 + i))
		}
	}
	fail(addr(40))
	if got := guessWait(g, "ana", other); got != time.Second {
		t.Fatalf("after 31 failures in the next fifteen minutes, Begin(ana, %s) waits %s, want 1s", other, got)
	}
	now = now.Add(time.Second)
	a, _ := g.Begin(ctx, "ana", other)
	a.Done()
	g.Reset("ana", other)
	fail(addr(41))
	if got := guessWait(g, "ana", other); got != 2*time.Second {
		t.Errorf("after the right secret from %s and one more failure, Begin(ana, %s) waits %s, want 2s", other, other, got)
	}
}

// The right secret from one address leaves the failures at the name from the others counted: addresses
// that fail up to the name's free count each minute, just after it came, get no more for it.
func TestGuessesRightSecretKeepsTheNameCount(t *testing.T) {
	start := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := start
	g := newGuesses(3, 10, func() time.Time { return now }, instrument.Providers{})
	ctx := context.Background()
	const owner = "198.51.100.7"
	guesses, refused := 0, 0
	for ; now.Sub(start) < time.Hour; now = now.Add(time.Minute) {
		if a, wait := g.Begin(ctx, "ana", owner); wait > 0 {
			refused++
		} else {
			a.Done()
			g.Reset("ana", owner)
		}
		for range 30 {
			a, wait := g.Begin(ctx, "ana", "203.0.113."+strconv.Itoa(guesses))
			if wait > 0 {
				break
			}
			a.Failed()
			guesses++
		}
	}
	// In each fifteen minutes: thirty free in the first, then one a minute as the wait doubles to a minute.
	if want := 4 * (30 + 14); guesses != want {
		t.Errorf("failures at ana in an hour, up to thirty a minute just after the right secret from %s = %d, want %d", owner, guesses, want)
	}
	if refused != 0 {
		t.Errorf("the right secret from %s, once a minute for an hour, was refused %d times, want 0", owner, refused)
	}
}

// A refused guess leaves nothing behind, and guesses that are never refused, each at a new name from a
// new address, push older ones out.
func TestGuessesBounded(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	newAddress := func(i int) string {
		return "2001:db8:" + strconv.FormatInt(int64(i>>16), 16) + ":" + strconv.FormatInt(int64(i&0xffff), 16) + "::/64"
	}
	const guesses = 2*ratelimit.MaxEntries + 100
	for _, tt := range []struct {
		name string
		key  func(i int) (name, address string)
		most int
	}{
		// The address waits after its eleventh failure.
		{"new names from one address", func(i int) (string, string) { return "guess" + strconv.Itoa(i), "203.0.113.9" }, 11 + 11},
		// The name waits after its thirty-first.
		{"one name from new addresses", func(i int) (string, string) { return "ana", newAddress(i) }, 31 + 1},
		{"new names from new addresses", func(i int) (string, string) { return "guess" + strconv.Itoa(i), newAddress(i) }, 2 * ratelimit.MaxEntries},
	} {
		t.Run(tt.name, func(t *testing.T) {
			address := ratelimit.NewBackoff(ratelimit.BackoffOptions{Free: 10, Base: time.Second, Max: time.Minute, Now: clock})
			g := ratelimit.NewGuesses(address, ratelimit.GuessOptions{Free: 3, NameFree: 30, NameWindow: 15 * time.Minute,
				Base: time.Second, Max: time.Minute, Now: clock})
			for i := range guesses {
				name, addr := tt.key(i)
				a, _ := g.Begin(context.Background(), name, addr)
				a.Failed()
			}
			if got := g.Len(); got > tt.most {
				t.Errorf("Len = %d after %d guesses, want at most %d", got, guesses, tt.most)
			}
			if got := address.Len(); got > ratelimit.MaxEntries {
				t.Errorf("the addresses' Len = %d after %d guesses, want at most %d", got, guesses, ratelimit.MaxEntries)
			}
		})
	}
}

// One refused guess is one refusal, counted against the count that asked for the longest wait.
func TestGuessesTelemetry(t *testing.T) {
	rec := instrumenttest.New(t)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	g := newGuesses(1, 3, func() time.Time { return now }, rec.Providers)
	ctx, end := rec.Start("POST /oauth/signin")
	fail := func(name string) time.Duration {
		a, wait := g.Begin(ctx, name, "203.0.113.9")
		a.Failed()
		return wait
	}
	fail("ana")
	fail("ana")
	if got := fail("ana"); got != time.Second {
		t.Errorf("a third guess at ana waits %s, want 1s for the two that failed", got)
	}
	fail("ben")
	fail("cat")
	if got := fail("dan"); got != time.Second {
		t.Errorf("a guess at a fourth name waits %s, want 1s for the address's four failures", got)
	}
	end()
	rec.Want("kazari.rate_limit.rejected_requests", 1, instrument.RateLimitScope.String(ratelimit.ScopeAccount))
	rec.Want("kazari.rate_limit.rejected_requests", 1, instrument.RateLimitScope.String(ratelimit.ScopeIP))
	if got := g.Len(); got != 6 {
		t.Errorf("Len = %d, want 6: three names and the address at each, nothing for the two refused guesses", got)
	}
}
