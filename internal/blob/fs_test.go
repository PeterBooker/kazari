package blob_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/blob"
)

func newFS(t *testing.T) *blob.FS {
	t.Helper()
	fs, err := blob.NewFS(filepath.Join(t.TempDir(), "blobs"), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestFSLayout(t *testing.T) {
	dir := t.TempDir()
	fs, err := blob.NewFS(dir, blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	hash, _, err := fs.Put(context.Background(), strings.NewReader("layout"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, hash[:2], hash)); err != nil {
		t.Fatalf("blob not at dir/<hash[0:2]>/<hash>: %v", err)
	}
	if _, _, err := fs.Put(context.Background(), strings.NewReader("layout")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".put-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestFSRemoveStaleTemp(t *testing.T) {
	dir := t.TempDir()
	fs, err := blob.NewFS(dir, blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	hash, _, err := fs.Put(ctx, strings.NewReader("kept"))
	if err != nil {
		t.Fatal(err)
	}
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	for name, mtime := range map[string]time.Time{
		".put-old":    cutoff.Add(-time.Minute),
		".put-recent": cutoff.Add(time.Minute),
		"README":      cutoff.Add(-time.Hour),
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	n, err := fs.RemoveStaleTemp(cutoff)
	if err != nil || n != 1 {
		t.Fatalf("RemoveStaleTemp = %d, %v; want 1, nil", n, err)
	}
	for name, want := range map[string]bool{".put-old": false, ".put-recent": true, "README": true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if got := err == nil; got != want {
			t.Errorf("%s present = %v, want %v", name, got, want)
		}
	}
	if _, err := fs.Stat(ctx, hash); err != nil {
		t.Errorf("blob after sweep: %v", err)
	}
}

func TestFSRejectsMalformedHash(t *testing.T) {
	fs, err := blob.NewFS(t.TempDir(), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, h := range []string{
		"",
		"abc",
		"../../../../etc/passwd",
		strings.Repeat("A", 64),
		strings.Repeat("g", 64),
		strings.Repeat("a", 63) + "/",
		strings.Repeat("a", 65),
	} {
		if _, err := fs.Open(ctx, h); !errors.Is(err, blob.ErrInvalidHash) {
			t.Errorf("Open(%q): err = %v, want ErrInvalidHash", h, err)
		}
		if _, err := fs.Stat(ctx, h); !errors.Is(err, blob.ErrInvalidHash) {
			t.Errorf("Stat(%q): err = %v, want ErrInvalidHash", h, err)
		}
		if err := fs.Delete(ctx, h); !errors.Is(err, blob.ErrInvalidHash) {
			t.Errorf("Delete(%q): err = %v, want ErrInvalidHash", h, err)
		}
	}
}

func TestFSListSkipsWhatIsNotABlob(t *testing.T) {
	dir := t.TempDir()
	fs, err := blob.NewFS(dir, blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	hash, _, err := fs.Put(ctx, strings.NewReader("listed"))
	if err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(dir, hash[:2], hash), mtime, mtime); err != nil {
		t.Fatal(err)
	}
	other := "ff"
	if hash[:2] == other {
		other = "00"
	}
	for _, name := range []string{
		".put-123",
		"README",
		hash,
		filepath.Join(hash[:2], ".put-456"),
		filepath.Join(hash[:2], "notes.txt"),
		filepath.Join(hash[:2], strings.ToUpper(hash)),
		filepath.Join(hash[:2], other+hash[2:]),
		filepath.Join("lost", hash),
		filepath.Join(strings.ToUpper(other), other+hash[2:]),
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("not a blob"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, hash[:2], hash[:2]+strings.Repeat("0", 62)), 0o755); err != nil {
		t.Fatal(err)
	}

	var got []blob.Info
	for info, err := range fs.List(ctx) {
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		got = append(got, info)
	}
	if len(got) != 1 || got[0].Hash != hash || got[0].Size != int64(len("listed")) || !got[0].ModTime.Equal(mtime) {
		t.Errorf("List = %+v, want only %s of size %d modified at %v", got, hash, len("listed"), mtime)
	}
}

func TestFSListCancelled(t *testing.T) {
	fs, err := blob.NewFS(t.TempDir(), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := fs.Put(context.Background(), strings.NewReader("listed")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var errs []error
	for _, err := range fs.List(ctx) {
		errs = append(errs, err)
	}
	if len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Errorf("List with a cancelled context yielded %v, want one context.Canceled", errs)
	}
}

func TestFSPutCancelled(t *testing.T) {
	dir := t.TempDir()
	fs, err := blob.NewFS(dir, blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := fs.Put(ctx, strings.NewReader("never")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put with cancelled context: err = %v, want context.Canceled", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("cancelled Put left %d entries", len(entries))
	}
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func put(t *testing.T, s *blob.FS, content []byte) string {
	t.Helper()
	hash, size, err := s.Put(context.Background(), bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if want := sum(content); hash != want {
		t.Fatalf("Put hash = %s, want %s", hash, want)
	}
	if size != int64(len(content)) {
		t.Fatalf("Put size = %d, want %d", size, len(content))
	}
	return hash
}

func readAll(t *testing.T, s *blob.FS, hash string) []byte {
	t.Helper()
	rc, err := s.Open(context.Background(), hash)
	if err != nil {
		t.Fatalf("Open(%s): %v", hash, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %s: %v", hash, err)
	}
	return b
}

func TestFSPutOpenRoundTrip(t *testing.T) {
	s := newFS(t)
	content := []byte(strings.Repeat("hello, kazari\n", 10000))
	hash := put(t, s, content)
	if got := readAll(t, s, hash); !bytes.Equal(got, content) {
		t.Fatalf("content mismatch: got %d bytes, want %d", len(got), len(content))
	}

	// The reader must seek, for http.ServeContent.
	rc, err := s.Open(context.Background(), hash)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	end, err := rc.Seek(0, io.SeekEnd)
	if err != nil {
		t.Fatalf("Seek end: %v", err)
	}
	if end != int64(len(content)) {
		t.Fatalf("Seek end = %d, want %d", end, len(content))
	}
	if _, err := rc.Seek(7, io.SeekStart); err != nil {
		t.Fatalf("Seek start: %v", err)
	}
	buf := make([]byte, 6)
	if _, err := io.ReadFull(rc, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "kazari" {
		t.Fatalf("read after seek = %q, want %q", buf, "kazari")
	}
}

func TestFSPutEmpty(t *testing.T) {
	s := newFS(t)
	hash := put(t, s, nil)
	if got := readAll(t, s, hash); len(got) != 0 {
		t.Fatalf("empty blob read %d bytes", len(got))
	}
}

func TestFSPutIdempotent(t *testing.T) {
	s := newFS(t)
	content := []byte("same bytes")
	h1 := put(t, s, content)
	h2 := put(t, s, content)
	if h1 != h2 {
		t.Fatalf("second Put hash = %s, want %s", h2, h1)
	}
	if got := readAll(t, s, h1); !bytes.Equal(got, content) {
		t.Fatalf("content after second Put = %q", got)
	}
}

func TestFSStat(t *testing.T) {
	s := newFS(t)
	content := []byte("twelve bytes")
	hash := put(t, s, content)
	size, err := s.Stat(context.Background(), hash)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if size != int64(len(content)) {
		t.Fatalf("Stat size = %d, want %d", size, len(content))
	}
	if _, err := s.Stat(context.Background(), sum([]byte("absent"))); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("Stat missing: err = %v, want ErrNotFound", err)
	}
}

func TestFSDelete(t *testing.T) {
	s := newFS(t)
	ctx := context.Background()
	hash := put(t, s, []byte("doomed"))
	keep := put(t, s, []byte("kept"))
	if err := s.Delete(ctx, hash); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Open(ctx, hash); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("Open after Delete: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Stat(ctx, hash); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("Stat after Delete: err = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, hash); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
	if got := readAll(t, s, keep); string(got) != "kept" {
		t.Fatalf("other blob = %q after Delete", got)
	}
	put(t, s, []byte("doomed"))
	if got := readAll(t, s, hash); string(got) != "doomed" {
		t.Fatalf("re-put blob = %q", got)
	}
}

func TestFSOpenMissing(t *testing.T) {
	s := newFS(t)
	_, err := s.Open(context.Background(), sum([]byte("never stored")))
	if !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("Open missing: err = %v, want ErrNotFound", err)
	}
}

type failingReader struct {
	data []byte
	err  error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		return 0, f.err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func TestFSFailedPutLeavesNothing(t *testing.T) {
	s := newFS(t)
	ctx := context.Background()
	partial := []byte(strings.Repeat("x", 4096))
	boom := errors.New("boom")
	_, _, err := s.Put(ctx, &failingReader{data: partial, err: boom})
	if !errors.Is(err, boom) {
		t.Fatalf("Put with failing reader: err = %v, want boom", err)
	}
	if _, err := s.Stat(ctx, sum(partial)); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("partial blob visible: Stat err = %v", err)
	}
}

func TestFSConcurrentPutSameContent(t *testing.T) {
	s := newFS(t)
	content := []byte(strings.Repeat("concurrent content ", 5000))
	want := sum(content)
	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			hash, _, err := s.Put(context.Background(), bytes.NewReader(content))
			if err != nil {
				errs <- err
				return
			}
			if hash != want {
				errs <- errors.New("hash mismatch: " + hash)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Put: %v", err)
	}
	if got := readAll(t, s, want); !bytes.Equal(got, content) {
		t.Fatalf("content after concurrent Put: %d bytes, want %d", len(got), len(content))
	}
}

func listed(t *testing.T, s *blob.FS) map[string]int64 {
	t.Helper()
	got := map[string]int64{}
	for info, err := range s.List(context.Background()) {
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if _, dup := got[info.Hash]; dup {
			t.Errorf("List yielded %s twice", info.Hash)
		}
		if info.ModTime.IsZero() {
			t.Errorf("List yielded %s with no ModTime", info.Hash)
		}
		got[info.Hash] = info.Size
	}
	return got
}

func TestFSList(t *testing.T) {
	s := newFS(t)
	ctx := context.Background()
	if got := listed(t, s); len(got) != 0 {
		t.Fatalf("List of an empty store = %v, want nothing", got)
	}
	kept := put(t, s, []byte("kept"))
	empty := put(t, s, nil)
	doomed := put(t, s, []byte("doomed"))
	put(t, s, []byte("kept"))
	if _, _, err := s.Put(ctx, &failingReader{data: []byte("partial"), err: errors.New("boom")}); err == nil {
		t.Fatal("Put with failing reader succeeded")
	}
	if err := s.Delete(ctx, doomed); err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{kept: 4, empty: 0}
	if diff := cmp.Diff(want, listed(t, s)); diff != "" {
		t.Errorf("List after puts, a failed put and a delete (-want +got):\n%s", diff)
	}
}

func TestFSListStopsEarly(t *testing.T) {
	s := newFS(t)
	for i := range 3 {
		put(t, s, []byte(strings.Repeat("x", i+1)))
	}
	n := 0
	s.List(context.Background())(func(_ blob.Info, err error) bool {
		if err != nil {
			t.Errorf("List: %v", err)
		}
		n++
		return false
	})
	if n != 1 {
		t.Errorf("List yielded %d times after yield returned false, want 1", n)
	}
	if got := listed(t, s); len(got) != 3 {
		t.Errorf("List after a break yielded %d blobs, want 3", len(got))
	}
}
