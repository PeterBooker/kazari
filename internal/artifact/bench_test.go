package artifact_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/sqlite"
)

func BenchmarkCreate2000Files(b *testing.B) {
	e := newEnv(b, artifact.Options{MaxFiles: 2000})
	alice := e.user(b, "alice")
	pad := strings.Repeat("x", 1000)
	n := 0
	for b.Loop() {
		b.StopTimer()
		n++
		in := make([]artifact.FileInput, 2000)
		for i := range in {
			in[i] = artifact.FileInput{Path: fmt.Sprintf("f/%04d.txt", i),
				Content: strings.NewReader(fmt.Sprintf("%d %d %s", n, i, pad))}
		}
		b.StartTimer()
		if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: fmt.Sprintf("bench-%d", n), Files: in}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCollectGarbageBatch(b *testing.B) {
	e := newEnv(b, artifact.Options{BlobGrace: time.Hour})
	n := 0
	for b.Loop() {
		b.StopTimer()
		for i := range 1000 {
			n++
			hash, size, err := e.blobs.Put(e.ctx, strings.NewReader(fmt.Sprintf("garbage %d %d", n, i)))
			if err != nil {
				b.Fatal(err)
			}
			if err := e.store.RecordBlobs(e.ctx, []artifact.StoredBlob{{Hash: hash, Size: size}}, e.clock.Now()); err != nil {
				b.Fatal(err)
			}
		}
		e.clock.Advance(2 * time.Hour)
		b.StartTimer()
		got, err := e.svc.CollectGarbage(e.ctx)
		if err != nil || got != 1000 {
			b.Fatalf("CollectGarbage = %d, %v; want 1000", got, err)
		}
	}
}

// BenchmarkUnreferencedBlobs runs the collector's query over 100,000 blobs, 1,000 old enough.
func BenchmarkUnreferencedBlobs(b *testing.B) {
	ctx := b.Context()
	db, err := sqlite.Open(ctx, filepath.Join(b.TempDir(), "kazari.db"), sqlite.Options{})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100000)
		INSERT INTO blob (hash, size, created_at) SELECT printf('%064x', i), 1, ? + i * 1000000000 FROM n`, start.UnixNano()); err != nil {
		b.Fatal(err)
	}
	store, err := artifact.NewStore(ctx, db.DB)
	if err != nil {
		b.Fatal(err)
	}
	before := start.Add(1001 * time.Second)
	for b.Loop() {
		got, err := store.UnreferencedBlobs(ctx, before, 1000)
		if err != nil || len(got) != 1000 {
			b.Fatalf("UnreferencedBlobs = %d hashes, %v; want 1000", len(got), err)
		}
	}
}
