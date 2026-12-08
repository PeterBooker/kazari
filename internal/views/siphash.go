package views

import (
	"encoding/binary"
	"math/bits"
)

// seedKeySize is a SipHash key.
const seedKeySize = 16

// siphash is SipHash-2-4 of a visitor's address and user agent, a zero byte between them. Its key is
// bytes that can be stored, as a hash/maphash seed cannot, and without the key a hash says nothing of
// what was hashed.
func siphash(key *[seedKeySize]byte, ip, ua string) uint64 {
	k0, k1 := binary.LittleEndian.Uint64(key[:8]), binary.LittleEndian.Uint64(key[8:])
	s := sipStream{h: sip{k0 ^ 0x736f6d6570736575, k1 ^ 0x646f72616e646f6d, k0 ^ 0x6c7967656e657261, k1 ^ 0x7465646279746573}}
	s.write(ip)
	s.byte(0)
	s.write(ua)
	h := &s.h
	h.block(s.word | uint64(len(ip)+1+len(ua))<<56)
	h[2] ^= 0xff
	for range 4 {
		h.round()
	}
	return h[0] ^ h[1] ^ h[2] ^ h[3]
}

// sipStream feeds a message to the hash in parts: word is the bytes not yet hashed, fill their bits.
type sipStream struct {
	h    sip
	word uint64
	fill uint
}

// write hashes s eight bytes at a time, wherever the bytes before it ended.
func (s *sipStream) write(str string) {
	for len(str) >= 8 {
		w := uint64(str[0]) | uint64(str[1])<<8 | uint64(str[2])<<16 | uint64(str[3])<<24 |
			uint64(str[4])<<32 | uint64(str[5])<<40 | uint64(str[6])<<48 | uint64(str[7])<<56
		str = str[8:]
		if s.fill == 0 {
			s.h.block(w)
			continue
		}
		s.h.block(s.word | w<<s.fill)
		s.word = w >> (64 - s.fill)
	}
	for i := range len(str) {
		s.byte(str[i])
	}
}

func (s *sipStream) byte(c byte) {
	s.word |= uint64(c) << s.fill
	if s.fill += 8; s.fill == 64 {
		s.h.block(s.word)
		s.word, s.fill = 0, 0
	}
}

type sip [4]uint64

// block mixes a word in with two rounds, on locals the compiler keeps in registers.
func (h *sip) block(m uint64) {
	v0, v1, v2, v3 := h[0], h[1], h[2], h[3]^m
	for range 2 {
		v0 += v1
		v1 = bits.RotateLeft64(v1, 13) ^ v0
		v0 = bits.RotateLeft64(v0, 32)
		v2 += v3
		v3 = bits.RotateLeft64(v3, 16) ^ v2
		v0 += v3
		v3 = bits.RotateLeft64(v3, 21) ^ v0
		v2 += v1
		v1 = bits.RotateLeft64(v1, 17) ^ v2
		v2 = bits.RotateLeft64(v2, 32)
	}
	h[0], h[1], h[2], h[3] = v0^m, v1, v2, v3
}

func (h *sip) round() {
	h[0] += h[1]
	h[1] = bits.RotateLeft64(h[1], 13) ^ h[0]
	h[0] = bits.RotateLeft64(h[0], 32)
	h[2] += h[3]
	h[3] = bits.RotateLeft64(h[3], 16) ^ h[2]
	h[0] += h[3]
	h[3] = bits.RotateLeft64(h[3], 21) ^ h[0]
	h[2] += h[1]
	h[1] = bits.RotateLeft64(h[1], 17) ^ h[2]
	h[2] = bits.RotateLeft64(h[2], 32)
}
