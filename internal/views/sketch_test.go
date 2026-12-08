package views_test

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/bits"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/views"
)

// The reference vectors of SipHash-2-4: the key 00..0f over the messages 00, 00 01, 00..07 and 00..0e,
// whose first byte is the zero between an empty address and the user agent.
func TestSiphash(t *testing.T) {
	var key [16]byte
	for i := range key {
		key[i] = byte(i)
	}
	tests := []struct {
		ua   string
		want uint64
	}{
		{"", 0x74f839c593dc67fd},
		{"\x01", 0x0d6c8009d9a94f5a},
		{"\x01\x02\x03\x04\x05\x06\x07", 0x93f5f5799a932462},
		{"\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e", 0xa129ca6149be45e5},
	}
	for _, tt := range tests {
		if got := views.Siphash(key, "", tt.ua); got != tt.want {
			t.Errorf("Siphash(00..0f, \"\", %q) = %#x, want %#x", tt.ua, got, tt.want)
		}
	}
	// The zero keeps an address and a user agent that share their bytes apart.
	if a, b := views.Siphash(key, "ab", "c"), views.Siphash(key, "a", "bc"); a == b {
		t.Errorf("Siphash(ab, c) and Siphash(a, bc) are both %#x, want them apart", a)
	}
}

// sipReference is SipHash-2-4 a byte at a time, as its paper gives it.
func sipReference(key [16]byte, msg []byte) uint64 {
	k0, k1 := binary.LittleEndian.Uint64(key[:8]), binary.LittleEndian.Uint64(key[8:])
	v := [4]uint64{k0 ^ 0x736f6d6570736575, k1 ^ 0x646f72616e646f6d, k0 ^ 0x6c7967656e657261, k1 ^ 0x7465646279746573}
	round := func() {
		v[0] += v[1]
		v[1] = bits.RotateLeft64(v[1], 13) ^ v[0]
		v[0] = bits.RotateLeft64(v[0], 32)
		v[2] += v[3]
		v[3] = bits.RotateLeft64(v[3], 16) ^ v[2]
		v[0] += v[3]
		v[3] = bits.RotateLeft64(v[3], 21) ^ v[0]
		v[2] += v[1]
		v[1] = bits.RotateLeft64(v[1], 17) ^ v[2]
		v[2] = bits.RotateLeft64(v[2], 32)
	}
	padded := append(bytes.Clone(msg), make([]byte, 8-len(msg)%8)...)
	padded[len(padded)-1] = byte(len(msg))
	for i := 0; i < len(padded); i += 8 {
		m := binary.LittleEndian.Uint64(padded[i:])
		v[3] ^= m
		round()
		round()
		v[0] ^= m
	}
	v[2] ^= 0xff
	for range 4 {
		round()
	}
	return v[0] ^ v[1] ^ v[2] ^ v[3]
}

// Whatever the lengths of the address and the user agent, the hash is that of the two with a zero between.
func TestSiphashLengths(t *testing.T) {
	key := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	text := strings.Repeat("Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0 ", 3)
	for ip := range 20 {
		for ua := range 70 {
			msg := append(append([]byte(text[:ip]), 0), text[ip:ip+ua]...)
			if got, want := views.Siphash(key, text[:ip], text[ip:ip+ua]), sipReference(key, msg); got != want {
				t.Errorf("Siphash of an address of %d bytes and a user agent of %d = %#x, want %#x", ip, ua, got, want)
			}
		}
	}
}

func hashes(seed uint64, n int) []uint64 {
	r := rand.New(rand.NewPCG(seed, 1))
	out := make([]uint64, n)
	for i := range out {
		out[i] = r.Uint64()
	}
	return out
}

func count(t *testing.T, sketch []byte) int64 {
	t.Helper()
	n, err := views.SketchCount(sketch)
	if err != nil {
		t.Fatalf("SketchCount: %v", err)
	}
	return n
}

// A sketch counts exactly up to SketchExact visitors, each once however often they come.
func TestSketchExact(t *testing.T) {
	for _, n := range []int{0, 1, 2, 100, views.SketchExact} {
		hs := hashes(1, n)
		if got := count(t, views.SketchOf(append(hs, hs...)...)); got != int64(n) {
			t.Errorf("count of %d visitors, each twice = %d, want %d", n, got, n)
		}
	}
}

// Past SketchExact the count is an estimate within a few standard errors of 0.8%.
func TestSketchEstimate(t *testing.T) {
	for _, n := range []int{views.SketchExact + 1, 10_000, 40_000, 60_000, 100_000, 1_000_000} {
		got := count(t, views.SketchOf(hashes(uint64(n), n)...))
		if off := math.Abs(float64(got)-float64(n)) / float64(n); off > 0.03 {
			t.Errorf("count of %d visitors = %d, off by %.1f%%, want within 3%%", n, got, 100*off)
		}
	}
}

// Sketches merge into the sketch of the visitors of both, in either form.
func TestSketchMerge(t *testing.T) {
	tests := []struct {
		name string
		a, b int
	}{
		{"exact and exact", 100, 200},
		{"exact and exact, past the exact", views.SketchExact - 10, 100},
		{"exact and estimate", 100, 20_000},
		{"estimate and exact", 20_000, 100},
		{"estimate and estimate", 20_000, 30_000},
		{"empty and exact", 0, 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The two share half of the smaller.
			a, b := hashes(1, tt.a), hashes(2, tt.b)
			shared := min(tt.a, tt.b) / 2
			copy(b, a[:shared])
			got, err := views.MergeSketches(views.SketchOf(a...), views.SketchOf(b...))
			if err != nil {
				t.Fatalf("MergeSketches: %v", err)
			}
			want := views.SketchOf(append(a, b...)...)
			if !bytes.Equal(got, want) {
				t.Errorf("merged sketch counts %d, the sketch of both %d; want the same sketch", count(t, got), count(t, want))
			}
		})
	}
}

func TestSketchRejects(t *testing.T) {
	dense := views.SketchOf(hashes(1, 10_000)...)
	bad := bytes.Clone(dense)
	bad[1] = 200
	tests := []struct {
		name string
		in   []byte
	}{
		{"nothing", nil},
		{"an unknown kind", []byte{9}},
		{"half a visitor", []byte{1, 0, 0}},
		{"visitors out of order", []byte{1, 0, 0, 0, 2, 0, 0, 0, 1}},
		{"a visitor twice", []byte{1, 0, 0, 0, 1, 0, 0, 0, 1}},
		{"too few registers", dense[:100]},
		{"a register past any rank", bad},
	}
	for _, tt := range tests {
		if n, err := views.SketchCount(tt.in); err == nil {
			t.Errorf("SketchCount(%s) = %d, want an error", tt.name, n)
		}
	}
}
