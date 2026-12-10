package views

import "github.com/PeterBooker/kazari/internal/db"

type Store = store

func NewStore(d *db.DB) *Store { return &store{db: d} }

type Filter = filter

// Mine is the pages owner holds within slugs; Every is every page within them.
func Mine(owner string, slugs ...string) Filter {
	return filter{owner: owner, mine: true, slugs: slugs}
}

func Every(slugs ...string) Filter { return filter{slugs: slugs} }

// TopArtifactsQuery is the statement TopArtifacts reads with, and its arguments.
var TopArtifactsQuery = topArtifacts

const SketchOverhead = sketchOverhead

// SketchOf is the stored form of the sketch of hashes.
func SketchOf(hashes ...uint64) []byte {
	var s sketch
	for _, h := range hashes {
		s.add(h, sketchRegisters)
	}
	return s.encode()
}

func SketchCount(b []byte) (int64, error) {
	s, err := decodeSketch(b)
	return s.count(), err
}

// MergeSketches is the stored form of a and b merged.
func MergeSketches(a, b []byte) ([]byte, error) {
	x, err := decodeSketch(a)
	if err != nil {
		return nil, err
	}
	y, err := decodeSketch(b)
	if err != nil {
		return nil, err
	}
	x.merge(&y)
	return x.encode(), nil
}

func Siphash(key [16]byte, ip, ua string) uint64 { return siphash(&key, ip, ua) }

// SketchBytes is what the recorder's sketches are charged.
func SketchBytes(rec *Recorder) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.sketchBytes
}
