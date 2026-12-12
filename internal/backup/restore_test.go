package backup_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/backup"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRestore(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"kazari.db": "db", "blobs/ab/abcd": "blob", "certmagic/acme/key": "key"})
	// What a stopped update left.
	writeTree(t, src, map[string]string{".kazari.db.part": "half", "blobs/ab/.abce.part": "half"})
	data := filepath.Join(t.TempDir(), "data")

	sum, err := backup.Restore(src, data, backup.RestoreOptions{})
	if err != nil {
		t.Fatalf("Restore into a new directory: %v", err)
	}
	if diff := cmp.Diff(backup.RestoreSummary{Files: 3, Bytes: 9}, sum); diff != "" {
		t.Errorf("Restore summary (-want +got):\n%s", diff)
	}
	want := map[string]string{"kazari.db": "db", "blobs/ab/abcd": "blob", "certmagic/acme/key": "key"}
	if diff := cmp.Diff(want, readTree(t, data)); diff != "" {
		t.Errorf("restored tree (-want +got):\n%s", diff)
	}
	if fi, err := os.Stat(filepath.Join(data, "kazari.db")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("kazari.db mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}

	if _, err := backup.Restore(src, data, backup.RestoreOptions{}); !errors.Is(err, backup.ErrNotEmpty) {
		t.Errorf("Restore into a used directory = %v, want ErrNotEmpty", err)
	}
}

func TestRestoreReplace(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"kazari.db": "new", "blobs/cd/cdef": "new blob"})
	data := t.TempDir()
	writeTree(t, data, map[string]string{
		"kazari.db": "old", "kazari.db-wal": "wal", "blobs/ab/abcd": "old blob", "uploads/u1/f": "staged",
		"certmagic/acme/key": "current key", "kazari.lock": "123\n",
	})

	if _, err := backup.Restore(src, data, backup.RestoreOptions{Replace: true}); err != nil {
		t.Fatalf("Restore with Replace: %v", err)
	}
	want := map[string]string{
		"kazari.db": "new", "blobs/cd/cdef": "new blob",
		// A backup without certificates leaves the current ones.
		"certmagic/acme/key": "current key", "kazari.lock": "123\n",
	}
	if diff := cmp.Diff(want, readTree(t, data)); diff != "" {
		t.Errorf("restored tree (-want +got):\n%s", diff)
	}
}

func TestRestoreIgnoresLockAndSocket(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"kazari.db": "db"})
	data := t.TempDir()
	writeTree(t, data, map[string]string{"kazari.lock": "", "admin.sock": ""})
	if _, err := backup.Restore(src, data, backup.RestoreOptions{}); err != nil {
		t.Errorf("Restore beside a lock file and a stale socket: %v", err)
	}
}

func TestRestoreNotBackup(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"notes.txt": "x"})
	if _, err := backup.Restore(src, t.TempDir(), backup.RestoreOptions{}); !errors.Is(err, backup.ErrNotBackup) {
		t.Errorf("Restore of a directory without kazari.db = %v, want ErrNotBackup", err)
	}
}

func TestRestoreArchive(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	archive := tarOf(t,
		tar.Header{Typeflag: tar.TypeReg, Name: "kazari.db"},
		tar.Header{Typeflag: tar.TypeDir, Name: "blobs/"},
		tar.Header{Typeflag: tar.TypeReg, Name: "blobs/ab/abcd"},
	)
	sum, err := backup.RestoreArchive(t.Context(), archive, data, backup.RestoreOptions{})
	if err != nil {
		t.Fatalf("RestoreArchive into a new directory: %v", err)
	}
	if diff := cmp.Diff(backup.RestoreSummary{Files: 2, Bytes: 22}, sum); diff != "" {
		t.Errorf("RestoreArchive summary (-want +got):\n%s", diff)
	}
	want := map[string]string{"kazari.db": "kazari.db", "blobs/ab/abcd": "blobs/ab/abcd"}
	if diff := cmp.Diff(want, readTree(t, data)); diff != "" {
		t.Errorf("restored tree (-want +got):\n%s", diff)
	}

	archive = tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "kazari.db"})
	if _, err := backup.RestoreArchive(t.Context(), archive, data, backup.RestoreOptions{}); !errors.Is(err, backup.ErrNotEmpty) {
		t.Errorf("RestoreArchive into a used directory = %v, want ErrNotEmpty", err)
	}
}

func TestRestoreArchiveReplace(t *testing.T) {
	data := t.TempDir()
	writeTree(t, data, map[string]string{
		"kazari.db": "old", "kazari.db-wal": "wal", "blobs/ab/abcd": "old blob", "uploads/u1/f": "staged",
		"certmagic/acme/key": "current key", "kazari.lock": "123\n",
		// What a stopped restore left.
		".restore.part/kazari.db": "half",
	})
	archive := tarOf(t,
		tar.Header{Typeflag: tar.TypeReg, Name: "kazari.db"},
		tar.Header{Typeflag: tar.TypeReg, Name: "blobs/cd/cdef"},
	)
	if _, err := backup.RestoreArchive(t.Context(), archive, data, backup.RestoreOptions{Replace: true}); err != nil {
		t.Fatalf("RestoreArchive with Replace: %v", err)
	}
	want := map[string]string{
		"kazari.db": "kazari.db", "blobs/cd/cdef": "blobs/cd/cdef",
		// An archive without certificates leaves the current ones.
		"certmagic/acme/key": "current key", "kazari.lock": "123\n",
	}
	if diff := cmp.Diff(want, readTree(t, data)); diff != "" {
		t.Errorf("restored tree (-want +got):\n%s", diff)
	}
}

// An archive that cannot be restored whole leaves the instance as it was.
func TestRestoreArchiveLeavesInstance(t *testing.T) {
	full, err := io.ReadAll(tarOf(t,
		tar.Header{Typeflag: tar.TypeReg, Name: "kazari.db"},
		tar.Header{Typeflag: tar.TypeReg, Name: "blobs/cd/cdef"},
	))
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		archive []byte
		want    error
	}{
		{"cut short", t.Context(), full[:len(full)-512], io.ErrUnexpectedEOF},
		{"no database", t.Context(), mustRead(t, tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "blobs/cd/cdef"})), backup.ErrNotBackup},
		{"unsafe entry", t.Context(), mustRead(t, tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "../kazari.db"})), backup.ErrUnsafeEntry},
		{"interrupted", canceled, full, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := t.TempDir()
			before := map[string]string{"kazari.db": "old", "blobs/ab/abcd": "old blob"}
			writeTree(t, data, before)
			_, err := backup.RestoreArchive(tc.ctx, bytes.NewReader(tc.archive), data, backup.RestoreOptions{Replace: true})
			if !errors.Is(err, tc.want) {
				t.Errorf("RestoreArchive = %v, want %v", err, tc.want)
			}
			if diff := cmp.Diff(before, readTree(t, data)); diff != "" {
				t.Errorf("data directory after a failed restore (-want +got):\n%s", diff)
			}
		})
	}
}

func mustRead(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRestoreDatabase(t *testing.T) {
	src := filepath.Join(t.TempDir(), "kazari-0033.db")
	copied := "SQLite format 3\x00the copy"
	writeTree(t, filepath.Dir(src), map[string]string{filepath.Base(src): copied})
	data := t.TempDir()
	writeTree(t, data, map[string]string{
		"kazari.db": "migrated", "kazari.db-wal": "wal", "blobs/ab/abcd": "blob", "uploads/u1/f": "staged",
		"certmagic/acme/key": "key", "kazari.lock": "123\n",
	})

	if _, err := backup.RestoreDatabase(src, data, backup.RestoreOptions{}); !errors.Is(err, backup.ErrNotEmpty) {
		t.Errorf("RestoreDatabase without Replace = %v, want ErrNotEmpty", err)
	}
	if _, err := backup.RestoreDatabase(filepath.Join(data, "kazari.db"), data, backup.RestoreOptions{Replace: true}); !errors.Is(err, backup.ErrLiveDatabase) {
		t.Errorf("RestoreDatabase of the instance's own database = %v, want ErrLiveDatabase", err)
	}
	sum, err := backup.RestoreDatabase(src, data, backup.RestoreOptions{Replace: true})
	if err != nil {
		t.Fatalf("RestoreDatabase with Replace: %v", err)
	}
	if diff := cmp.Diff(backup.RestoreSummary{Files: 1, Bytes: int64(len(copied))}, sum); diff != "" {
		t.Errorf("RestoreDatabase summary (-want +got):\n%s", diff)
	}
	want := map[string]string{"kazari.db": copied, "blobs/ab/abcd": "blob", "certmagic/acme/key": "key", "kazari.lock": "123\n"}
	if diff := cmp.Diff(want, readTree(t, data)); diff != "" {
		t.Errorf("restored tree (-want +got):\n%s", diff)
	}
	if fi, err := os.Stat(filepath.Join(data, "kazari.db")); err != nil {
		t.Errorf("Stat(kazari.db): %v", err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Errorf("kazari.db mode = %v, want 0600", fi.Mode().Perm())
	}
}

// A copy holds no blobs: restored where there is no instance, it would leave pages without files.
func TestRestoreDatabaseNeedsInstance(t *testing.T) {
	src := filepath.Join(t.TempDir(), "kazari.db")
	writeTree(t, filepath.Dir(src), map[string]string{"kazari.db": "SQLite format 3\x00backup"})
	data := filepath.Join(t.TempDir(), "data")
	if _, err := backup.RestoreDatabase(src, data, backup.RestoreOptions{Replace: true}); !errors.Is(err, backup.ErrNoInstance) {
		t.Errorf("RestoreDatabase into a new directory = %v, want ErrNoInstance", err)
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("RestoreDatabase that was refused made the data directory: %v", err)
	}
}

func TestIsDatabase(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"copy.db": "SQLite format 3\x00rest", "backup.tar": "kazari.db\x00\x00\x00", "short": "SQLite"})
	for name, want := range map[string]bool{"copy.db": true, "backup.tar": false, "short": false} {
		if got, err := backup.IsDatabase(filepath.Join(dir, name)); err != nil || got != want {
			t.Errorf("IsDatabase(%s) = %v, %v; want %v", name, got, err, want)
		}
	}
}

// A link to a backup, such as latest, restores the backup it names.
func TestRestoreThroughLink(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"kazari.db": "db", "blobs/ab/abcd": "blob"})
	link := filepath.Join(t.TempDir(), "latest")
	if err := os.Symlink(src, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	data := filepath.Join(t.TempDir(), "data")
	writeTree(t, data, map[string]string{"kazari.db": "old", "blobs/cd/cdef": "old blob"})
	sum, err := backup.Restore(link, data, backup.RestoreOptions{Replace: true})
	if err != nil {
		t.Fatalf("Restore through a link: %v", err)
	}
	want := map[string]string{"kazari.db": "db", "blobs/ab/abcd": "blob"}
	if diff := cmp.Diff(want, readTree(t, data)); diff != "" || sum.Files != 2 {
		t.Errorf("Restore through a link: %d files (-want +got):\n%s", sum.Files, diff)
	}
}
