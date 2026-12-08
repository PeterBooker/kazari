package views

import (
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
	"slices"
)

const (
	// sketchPrecision is the bits of a hash that choose a register: 2^14 registers estimate within about
	// 0.8% (1.04/sqrt(m)).
	sketchPrecision = 14
	sketchRegisters = 1 << sketchPrecision
	// sketchRest is the bits after the register's that a visitor keeps: with them a sparse sketch tells
	// visitors apart exactly, and a register holds how many of them lead with zeros.
	sketchRest = 32 - sketchPrecision
	// SketchExact is the visitors a sketch counts exactly, as a sorted list no larger than the registers;
	// past it the sketch is the registers, and its count an estimate.
	SketchExact = sketchRegisters / 4

	sketchSparse = 1
	sketchDense  = 2
)

var errSketch = errors.New("views: not a visitor sketch")

// sketch counts distinct visitors from their hashes: a HyperLogLog whose small form is exact. It keeps 32
// bits of a hash at most, and two sketches of hashes under one seed merge into the sketch of both.
// The zero sketch is empty.
type sketch struct {
	// sparse is the top 32 bits of each hash, ascending; nil once dense.
	sparse []uint32
	// dense is a register for each of the 2^14 values of a hash's top bits.
	dense []uint8
}

// size is the bytes the sketch holds.
func (s *sketch) size() int {
	if s.dense != nil {
		return sketchRegisters
	}
	return 4 * len(s.sparse)
}

// add reports whether the visitor changed the sketch, and the bytes it grew by. A sketch that would grow
// by more than room is left as it is, and full is true.
func (s *sketch) add(hash uint64, room int) (changed bool, grew int, full bool) {
	v := uint32(hash >> 32)
	if s.dense != nil {
		return s.set(v), 0, false
	}
	i, found := slices.BinarySearch(s.sparse, v)
	if found {
		return false, 0, false
	}
	if len(s.sparse) < SketchExact {
		if room < 4 {
			return false, 0, true
		}
		s.sparse = slices.Insert(s.sparse, i, v)
		return true, 4, false
	}
	grew = sketchRegisters - s.size()
	if room < grew {
		return false, 0, true
	}
	s.densify()
	s.set(v)
	return true, grew, false
}

func (s *sketch) densify() {
	s.dense = make([]uint8, sketchRegisters)
	for _, v := range s.sparse {
		s.set(v)
	}
	s.sparse = nil
}

// set raises v's register to its rank, the zeros its rest leads with and one; a rest of nothing but zeros
// ranks past every other.
func (s *sketch) set(v uint32) bool {
	rank := uint8(bits.LeadingZeros32(v<<sketchPrecision|1<<(sketchPrecision-1)) + 1)
	if i := v >> sketchRest; s.dense[i] < rank {
		s.dense[i] = rank
		return true
	}
	return false
}

// merge adds o's visitors to s; o is not changed.
func (s *sketch) merge(o *sketch) {
	if o.dense != nil {
		if s.dense == nil {
			s.densify()
		}
		for i, r := range o.dense {
			s.dense[i] = max(s.dense[i], r)
		}
		return
	}
	if s.dense != nil {
		for _, v := range o.sparse {
			s.set(v)
		}
		return
	}
	both := make([]uint32, 0, len(s.sparse)+len(o.sparse))
	both = append(append(both, s.sparse...), o.sparse...)
	slices.Sort(both)
	s.sparse = slices.Compact(both)
	if len(s.sparse) > SketchExact {
		s.densify()
	}
}

// count is the visitors added: exact while sparse, else Ertl's estimator of the registers, which needs no
// correction between the small and the large range.
func (s *sketch) count() int64 {
	if s.dense == nil {
		return int64(len(s.sparse))
	}
	const q = sketchRest
	var c [q + 2]int
	for _, r := range s.dense {
		c[r]++
	}
	const m = float64(sketchRegisters)
	z := m * tau(1-float64(c[q+1])/m)
	for k := q; k >= 1; k-- {
		z = 0.5 * (z + float64(c[k]))
	}
	z += m * sigma(float64(c[0])/m)
	// No more than the hashes a sketch can tell apart: registers all at the top rank estimate without end.
	return int64(math.Round(min(m*m/(2*math.Ln2*z), 1<<32)))
}

func sigma(x float64) float64 {
	if x == 1 {
		return math.Inf(1)
	}
	y, z := 1.0, x
	for {
		x *= x
		prev := z
		z += x * y
		y += y
		if z == prev {
			return z
		}
	}
}

func tau(x float64) float64 {
	if x == 0 || x == 1 {
		return 0
	}
	y, z := 1.0, 1-x
	for {
		x = math.Sqrt(x)
		prev := z
		y *= 0.5
		z -= (1 - x) * (1 - x) * y
		if z == prev {
			return z / 3
		}
	}
}

// encode is the stored form: a byte for the kind, then the list, big-endian, or the registers.
func (s *sketch) encode() []byte {
	if s.dense != nil {
		return append([]byte{sketchDense}, s.dense...)
	}
	out := make([]byte, 1, 1+4*len(s.sparse))
	out[0] = sketchSparse
	for _, v := range s.sparse {
		out = binary.BigEndian.AppendUint32(out, v)
	}
	return out
}

// decodeSketch reads what encode wrote, and nothing else.
func decodeSketch(b []byte) (sketch, error) {
	if len(b) == 0 {
		return sketch{}, errSketch
	}
	body := b[1:]
	switch b[0] {
	case sketchSparse:
		if len(body)%4 != 0 || len(body)/4 > SketchExact {
			return sketch{}, errSketch
		}
		var s sketch
		if len(body) > 0 {
			s.sparse = make([]uint32, len(body)/4)
		}
		for i := range s.sparse {
			s.sparse[i] = binary.BigEndian.Uint32(body[4*i:])
			if i > 0 && s.sparse[i] <= s.sparse[i-1] {
				return sketch{}, errSketch
			}
		}
		return s, nil
	case sketchDense:
		if len(body) != sketchRegisters {
			return sketch{}, errSketch
		}
		for _, r := range body {
			if r > sketchRest+1 {
				return sketch{}, errSketch
			}
		}
		return sketch{dense: slices.Clone(body)}, nil
	}
	return sketch{}, errSketch
}
