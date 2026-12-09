package artifact_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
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
	db, err := db.Open(ctx, filepath.Join(b.TempDir(), "kazari.db"), db.Options{})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100000)
		INSERT INTO blob (hash, size, created_at) SELECT printf('%064x', i), 1, ? + i * 1000000000 FROM n`, start.UnixNano()); err != nil {
		b.Fatal(err)
	}
	store, err := artifact.NewStore(ctx, db)
	if err != nil {
		b.Fatal(err)
	}
	before := start.Add(1001 * time.Second)
	for b.Loop() {
		got, _, err := store.UnreferencedBlobs(ctx, before, artifact.BlobCursor{}, 1000)
		if err != nil || len(got) != 1000 {
			b.Fatalf("UnreferencedBlobs = %d hashes, %v; want 1000", len(got), err)
		}
	}
}

// BenchmarkResolve is the three lookups a page view makes: the published
// version or a pinned one, then the file.
func BenchmarkResolve(b *testing.B) {
	e := newEnv(b, artifact.Options{})
	alice := e.user(b, "alice")
	in := make([]artifact.FileInput, 200)
	for i := range in {
		in[i] = artifact.FileInput{Path: fmt.Sprintf("css/%04d.css", i), Content: strings.NewReader(fmt.Sprintf("body{order:%d}", i))}
	}
	in = append(in, artifact.FileInput{Path: "index.html", Content: strings.NewReader("<!doctype html><title>Bench</title>")})
	if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "bench", Files: in}); err != nil {
		b.Fatal(err)
	}
	p, err := e.svc.ResolvePublished(e.ctx, "bench")
	if err != nil {
		b.Fatal(err)
	}

	b.Run("published", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := e.svc.ResolvePublished(e.ctx, "bench"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("version", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := e.svc.ResolveVersion(e.ctx, "bench", 1); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("file", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, found, err := e.svc.File(e.ctx, p.VersionID, "css/0100.css"); err != nil || !found {
				b.Fatalf("File(css/0100.css) = %t, %v; want it found", found, err)
			}
		}
	})
	b.Run("file-missing", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, found, err := e.svc.File(e.ctx, p.VersionID, "missing.css"); err != nil || found {
				b.Fatalf("File(missing.css) = %t, %v; want it missing", found, err)
			}
		}
	})
}
