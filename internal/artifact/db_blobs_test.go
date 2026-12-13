package artifact_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
)

func TestStoreKnownBlobs(t *testing.T) {
	h := newHarness(t)
	h.mkUser("alice")
	free, used := hashOf("free"), hashOf("used")
	if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: free, Size: 4}}, at(0)); err != nil {
		t.Fatal(err)
	}
	h.create(t, newArtifact("demo", "alice", at(0)), file("used.txt", "used"))

	hashes := []string{free, used, hashOf("unknown")}
	for i := range 2000 {
		hashes = append(hashes, hashOf(strconv.Itoa(i)))
	}
	got, err := h.store.KnownBlobs(h.ctx, hashes)
	if err != nil {
		t.Fatalf("KnownBlobs: %v", err)
	}
	if diff := cmp.Diff(map[string]bool{free: true, used: true}, got); diff != "" {
		t.Errorf("KnownBlobs of a recorded, a referenced and unknown hashes (-want +got):\n%s", diff)
	}
	if got, err := h.store.KnownBlobs(h.ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("KnownBlobs(nil) = %v, %v; want none, nil", got, err)
	}
}

func TestStoreDeleteBlobs(t *testing.T) {
	h := newHarness(t)
	h.mkUser("alice")
	old, recent, kept, used := hashOf("old"), hashOf("recent"), hashOf("kept"), hashOf("used")
	for hash, created := range map[string]time.Duration{old: 0, recent: 2 * time.Hour, kept: 0} {
		if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: hash, Size: 5}}, at(created)); err != nil {
			t.Fatal(err)
		}
	}
	h.create(t, newArtifact("demo", "alice", at(0)), file("used.txt", "used"))

	n, err := h.store.DeleteBlobs(h.ctx, []string{old, recent, used, hashOf("unknown")}, at(time.Hour))
	if err != nil {
		t.Fatalf("DeleteBlobs: %v", err)
	}
	if n != 1 {
		t.Errorf("DeleteBlobs = %d, want 1: the old row only, not the recent, the referenced or the unknown one", n)
	}
	got, _, err := h.store.UnreferencedBlobs(h.ctx, at(3*time.Hour), artifact.BlobCursor{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{kept, recent}
	slices.Sort(want)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("UnreferencedBlobs after DeleteBlobs (-want +got):\n%s", diff)
	}
	if referenced, err := h.store.BlobReferenced(h.ctx, used); err != nil || !referenced {
		t.Errorf("BlobReferenced(used) after DeleteBlobs = %v, %v; want true", referenced, err)
	}
	if n, err := h.store.DeleteBlobs(h.ctx, nil, at(time.Hour)); err != nil || n != 0 {
		t.Errorf("DeleteBlobs(nil) = %d, %v; want 0, nil", n, err)
	}
}

func TestStoreBlobs(t *testing.T) {
	h := newHarness(t)
	h.mkUser("alice")
	free1, free2, used := hashOf("free1"), hashOf("free2"), hashOf("used")
	for _, hash := range []string{free2, free1} {
		if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: hash, Size: 5}}, at(0)); err != nil {
			t.Fatal(err)
		}
	}
	h.create(t, newArtifact("demo", "alice", at(0)), file("used.txt", "used"))

	unref := func(before time.Time, limit int) []string {
		t.Helper()
		got, _, err := h.store.UnreferencedBlobs(h.ctx, before, artifact.BlobCursor{}, limit)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		return got
	}
	sorted := func(s ...string) []string { slices.Sort(s); return s }

	if got := unref(at(0), 10); len(got) != 0 {
		t.Fatalf("UnreferencedBlobs before creation = %v, want none (strictly before)", got)
	}
	if diff := cmp.Diff(sorted(free1, free2), unref(at(time.Hour), 10)); diff != "" {
		t.Fatalf("UnreferencedBlobs (-want +got):\n%s", diff)
	}
	if got := unref(at(time.Hour), 1); len(got) != 1 {
		t.Fatalf("UnreferencedBlobs limit 1 returned %d", len(got))
	}

	if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: free1, Size: 5}}, at(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{free2}, unref(at(time.Hour), 10)); diff != "" {
		t.Fatalf("after re-record (-want +got):\n%s", diff)
	}
	if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: free1, Size: 5}}, at(0)); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{free2}, unref(at(time.Hour), 10)); diff != "" {
		t.Fatalf("after older re-record (-want +got):\n%s", diff)
	}

	for hash, want := range map[string]bool{free1: false, used: true, hashOf("unknown"): false} {
		got, err := h.store.BlobReferenced(h.ctx, hash)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("BlobReferenced(%s) = %v, want %v", hash, got, want)
		}
	}

	if err := h.store.DeleteBlob(h.ctx, free2); err != nil {
		t.Fatal(err)
	}
	if got := unref(at(3*time.Hour), 10); !slices.Equal(got, []string{free1}) {
		t.Fatalf("after DeleteBlob = %v, want [free1]", got)
	}
	if err := h.store.DeleteBlob(h.ctx, free2); err != nil {
		t.Fatalf("DeleteBlob of missing row: %v", err)
	}

	if err := h.store.Purge(h.ctx, "demo", at(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(sorted(free1, used), unref(at(3*time.Hour), 10)); diff != "" {
		t.Fatalf("after purge (-want +got):\n%s", diff)
	}
}

func TestStoreBlobTotals(t *testing.T) {
	h := newHarness(t)
	if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: hashOf("a"), Size: 10}, {Hash: hashOf("b"), Size: 32}}, at(0)); err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: hashOf("b"), Size: 32}}, at(0)); err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordBlobs(h.ctx, nil, at(0)); err != nil {
		t.Fatalf("RecordBlobs(nil): %v", err)
	}
	blobs, err := h.store.BlobTotals(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if blobs.Count != 2 || blobs.Bytes != 42 {
		t.Errorf("BlobTotals = %+v, want the two recorded blobs, each once", blobs)
	}
}

// The collector's selection reads on from a cursor: batch after batch it returns
// each unreferenced blob old enough once, oldest first, whatever the batch's
// size and however many share a created_at.
func TestStoreUnreferencedBlobsAfter(t *testing.T) {
	h := newHarness(t)
	h.mkUser("alice")
	if got, last, err := h.store.UnreferencedBlobs(h.ctx, at(time.Hour), artifact.BlobCursor{}, 10); err != nil || len(got) != 0 || last != (artifact.BlobCursor{}) {
		t.Errorf("UnreferencedBlobs with no blobs = %v, %+v, %v; want none and the cursor given", got, last, err)
	}

	record := func(created time.Duration, contents ...string) []string {
		t.Helper()
		var hashes []string
		for _, c := range contents {
			hashes = append(hashes, hashOf(c))
			if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: hashOf(c), Size: 5}}, at(created)); err != nil {
				t.Fatal(err)
			}
		}
		slices.Sort(hashes)
		return hashes
	}
	want := record(0, "tie 1", "tie 2", "tie 3", "tie 4", "tie 5")
	h.create(t, newArtifact("demo", "alice", at(0)), file("a.txt", "used a"), file("b.txt", "used b"), file("c.txt", "used c"))
	want = append(want, record(time.Minute, "later 1", "later 2", "later 3")...)
	h.create(t, newArtifact("later", "alice", at(time.Minute)), file("d.txt", "used d"))
	want = append(want, record(2*time.Minute, "last")...)
	record(time.Hour, "at the cutoff")
	record(2*time.Hour, "recent")

	for _, limit := range []int{1, 2, 3, 5, len(want), 100} {
		var got []string
		var after artifact.BlobCursor
		for page := 1; ; page++ {
			if page > len(want)+1 {
				t.Errorf("UnreferencedBlobs limit %d: page %d of %d blobs, the cursor does not advance", limit, page, len(want))
				break
			}
			hashes, last, err := h.store.UnreferencedBlobs(h.ctx, at(time.Hour), after, limit)
			if err != nil {
				t.Fatalf("UnreferencedBlobs limit %d page %d: %v", limit, page, err)
			}
			if len(hashes) > limit {
				t.Errorf("UnreferencedBlobs limit %d page %d returned %d hashes", limit, page, len(hashes))
			}
			if len(hashes) == 0 {
				if last != after {
					t.Errorf("UnreferencedBlobs limit %d page %d: no hashes and cursor %+v, want the one given, %+v", limit, page, last, after)
				}
				break
			}
			got, after = append(got, hashes...), last
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("UnreferencedBlobs in pages of %d (-want +got):\n%s", limit, diff)
		}
	}
}

func TestReferencedBlobs(t *testing.T) {
	h := newHarness(t)
	h.mkUser("alice")
	if err := h.store.RecordBlobs(h.ctx, []artifact.StoredBlob{{Hash: hashOf("free"), Size: 4}}, at(0)); err != nil {
		t.Fatal(err)
	}
	h.create(t, newArtifact("one", "alice", at(0)), file("a.txt", "shared"), file("b.txt", "only one"))
	h.create(t, newArtifact("two", "alice", at(0)), file("a.txt", "shared"))

	got, err := artifact.ReferencedBlobs(h.ctx, h.db)
	if err != nil {
		t.Fatalf("ReferencedBlobs: %v", err)
	}
	want := []string{hashOf("shared"), hashOf("only one")}
	slices.Sort(want)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ReferencedBlobs of two pages sharing a file, beside an unreferenced blob (-want +got):\n%s", diff)
	}
}
