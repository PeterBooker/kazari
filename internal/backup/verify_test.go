package backup_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/db"
)

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func blobPath(dir, content string) string {
	h := hashOf(content)
	return filepath.Join(dir, "blobs", h[:2], h)
}

// verifiable is an instance with two pages and a backup of it, as an archive and as a directory.
func verifiable(t *testing.T) (in *instance, archive []byte, dir string) {
	t.Helper()
	in = newInstance(t)
	in.publish(t, "one", map[string]string{"index.html": "<h1>one</h1>", "shared.txt": "in both"})
	in.publish(t, "two", map[string]string{"index.html": "<h1>two</h1>", "shared.txt": "in both"})
	var b bytes.Buffer
	s := in.service(backup.Options{ConfigFile: []byte(configFile), Variables: variables})
	if _, err := s.Write(t.Context(), &b, backup.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(t.TempDir(), "backup")
	if err := backup.Extract(bytes.NewReader(b.Bytes()), dir); err != nil {
		t.Fatal(err)
	}
	return in, b.Bytes(), dir
}

func verifyOptions(t *testing.T) backup.VerifyOptions {
	t.Helper()
	return backup.VerifyOptions{Referenced: artifact.ReferencedBlobs, TempDir: t.TempDir()}
}

func TestVerify(t *testing.T) {
	_, archive, dir := verifiable(t)
	want := backup.Verification{
		BlobsChecked: true, Blobs: 3, Bytes: int64(len("<h1>one</h1>") + len("<h1>two</h1>") + len("in both")),
		Config: true, Variables: variables,
	}

	got, err := backup.Verify(t.Context(), dir, verifyOptions(t))
	if err != nil {
		t.Fatalf("Verify of a sound directory: %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" || !got.OK() {
		t.Errorf("Verify of a sound directory, OK %v (-want +got):\n%s", got.OK(), diff)
	}

	opts := verifyOptions(t)
	got, err = backup.VerifyArchive(t.Context(), bytes.NewReader(archive), opts)
	if err != nil {
		t.Fatalf("VerifyArchive of a sound archive: %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" || !got.OK() {
		t.Errorf("VerifyArchive of a sound archive, OK %v (-want +got):\n%s", got.OK(), diff)
	}
	if left, err := os.ReadDir(opts.TempDir); err != nil || len(left) != 0 {
		t.Errorf("VerifyArchive left %v in its temporary directory, %v", left, err)
	}
}

func TestVerifyFindsMissingAndDamagedBlobs(t *testing.T) {
	_, archive, dir := verifiable(t)
	if err := os.Remove(blobPath(dir, "<h1>one</h1>")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blobPath(dir, "in both"), []byte("in bath"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := backup.Verify(t.Context(), dir, verifyOptions(t))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got.OK() || !cmp.Equal(got.Missing, []string{hashOf("<h1>one</h1>")}) || !cmp.Equal(got.Damaged, []string{hashOf("in both")}) {
		t.Errorf("Verify of a directory with a blob gone and one changed = OK %v, missing %q, damaged %q; want %q, %q",
			got.OK(), got.Missing, got.Damaged, hashOf("<h1>one</h1>"), hashOf("in both"))
	}

	start, size := bodyOf(t, archive, "blobs/"+hashOf("in both")[:2]+"/"+hashOf("in both"))
	changed := slices.Clone(archive)
	changed[start+size-1] ^= 1
	got, err = backup.VerifyArchive(t.Context(), bytes.NewReader(changed), verifyOptions(t))
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if got.OK() || len(got.Missing) != 0 || !cmp.Equal(got.Damaged, []string{hashOf("in both")}) {
		t.Errorf("VerifyArchive with a blob changed = OK %v, missing %q, damaged %q; want damaged %q",
			got.OK(), got.Missing, got.Damaged, hashOf("in both"))
	}
}

// An archive for --update leaves out the blobs the caller holds: alone, it is no whole backup.
func TestVerifyArchiveFindsBlobsLeftOut(t *testing.T) {
	in, _, dir := verifiable(t)
	partial, _ := write(t, in.service(backup.Options{}), dir)
	got, err := backup.VerifyArchive(t.Context(), bytes.NewReader(partial), verifyOptions(t))
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if got.OK() || len(got.Missing) != 3 {
		t.Errorf("VerifyArchive of an update's archive = OK %v, missing %q; want all 3 blobs missing", got.OK(), got.Missing)
	}
}

func TestVerifyFindsDamagedDatabase(t *testing.T) {
	_, _, dir := verifiable(t)
	d, err := db.Open(t.Context(), filepath.Join(dir, "kazari.db"), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// An index whose definition no longer matches its entries.
	for _, q := range []string{
		`PRAGMA writable_schema = ON`,
		`UPDATE sqlite_schema SET sql = 'CREATE INDEX version_file_blob ON version_file(path)' WHERE name = 'version_file_blob'`,
	} {
		if _, err := d.ExecContext(t.Context(), q); err != nil {
			d.Close()
			t.Fatalf("%s: %v", q, err)
		}
	}
	d.Close()

	got, err := backup.Verify(t.Context(), dir, verifyOptions(t))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got.OK() || len(got.Integrity) == 0 {
		t.Errorf("Verify of a damaged database = OK %v, integrity %q; want problems", got.OK(), got.Integrity)
	}
}

// A reference in a database from elsewhere is never a path.
func TestVerifyReferenceThatIsNoHash(t *testing.T) {
	_, _, dir := verifiable(t)
	outside := filepath.Join(filepath.Dir(dir), "secret")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := verifyOptions(t)
	opts.Referenced = func(context.Context, *db.DB) ([]string, error) { return []string{"../../secret", "AB"}, nil }
	got, err := backup.Verify(t.Context(), dir, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if want := []string{"../../secret", "AB"}; !cmp.Equal(got.Missing, want) || got.Bytes != 0 {
		t.Errorf("Verify with references that are no hash = missing %q, %d bytes read; want %q, none", got.Missing, got.Bytes, want)
	}
}

func TestVerifyRefuses(t *testing.T) {
	_, archive, dir := verifiable(t)
	if err := os.WriteFile(filepath.Join(dir, "kazari.db-wal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Verify(t.Context(), dir, verifyOptions(t)); !errors.Is(err, backup.ErrLive) {
		t.Errorf("Verify of a directory with a write-ahead log = %v, want ErrLive", err)
	}
	if _, err := backup.Verify(t.Context(), t.TempDir(), verifyOptions(t)); !errors.Is(err, backup.ErrNotBackup) {
		t.Errorf("Verify of an empty directory = %v, want ErrNotBackup", err)
	}
	notDB := t.TempDir()
	writeTree(t, notDB, map[string]string{"kazari.db": "not a database"})
	if _, err := backup.Verify(t.Context(), notDB, verifyOptions(t)); !errors.Is(err, backup.ErrNotBackup) {
		t.Errorf("Verify of a kazari.db that is no database = %v, want ErrNotBackup", err)
	}

	for _, tc := range []struct {
		name    string
		archive []byte
		want    error
	}{
		{"cut short", archive[:len(archive)-1024], io.ErrUnexpectedEOF},
		{"no database", archiveOf(t), backup.ErrNotBackup},
	} {
		opts := verifyOptions(t)
		if _, err := backup.VerifyArchive(t.Context(), bytes.NewReader(tc.archive), opts); !errors.Is(err, tc.want) {
			t.Errorf("VerifyArchive of an archive %s = %v, want %v", tc.name, err, tc.want)
		}
		if left, err := os.ReadDir(opts.TempDir); err != nil || len(left) != 0 {
			t.Errorf("VerifyArchive of an archive %s left %v in its temporary directory, %v", tc.name, left, err)
		}
	}
}

// A symlink in a backup directory fails the check as it fails a restore, so a
// backup that passes verify does not then fail restore-backup.
func TestVerifyRefusesSymlinks(t *testing.T) {
	for _, target := range []string{"blob", "blobs dir"} {
		_, _, dir := verifiable(t)
		blob := blobPath(dir, "in both")
		elsewhere := filepath.Join(t.TempDir(), "elsewhere")
		var link string
		switch target {
		case "blob":
			if err := os.Rename(blob, elsewhere); err != nil {
				t.Fatalf("move %s: %v", blob, err)
			}
			link = blob
		case "blobs dir":
			if err := os.Rename(filepath.Dir(blob), elsewhere); err != nil {
				t.Fatalf("move %s: %v", filepath.Dir(blob), err)
			}
			link = filepath.Dir(blob)
		}
		if err := os.Symlink(elsewhere, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := backup.Verify(t.Context(), dir, verifyOptions(t)); !errors.Is(err, backup.ErrUnsafeEntry) {
			t.Errorf("Verify with a symlinked %s = %v, want ErrUnsafeEntry", target, err)
		}
		if _, err := backup.Restore(dir, filepath.Join(t.TempDir(), "data"), backup.RestoreOptions{}); !errors.Is(err, backup.ErrUnsafeEntry) {
			t.Errorf("Restore with a symlinked %s = %v, want ErrUnsafeEntry", target, err)
		}
	}
}
