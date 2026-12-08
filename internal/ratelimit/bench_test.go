package ratelimit

import (
	"strconv"
	"testing"
)

// BenchmarkReserve is one allowed request against a limiter that already
// follows 10,000 addresses.
func BenchmarkReserve(b *testing.B) {
	l := New(1<<30, Options{Scope: ScopeIP})
	keys := make([]string, 10000)
	for i := range keys {
		keys[i] = "203.0." + strconv.Itoa(i/256) + "." + strconv.Itoa(i%256)
		l.Reserve(b.Context(), keys[i])
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		if d := l.Reserve(b.Context(), keys[i%len(keys)]); d != 0 {
			b.Fatalf("Reserve(%q) = %v, want 0", keys[i%len(keys)], d)
		}
		i++
	}
}
