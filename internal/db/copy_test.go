package db_test

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/db"
)

func migrations(t *testing.T) (fs.FS, []string) {
	t.Helper()
	sub, err := fs.Sub(db.MigrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(sub, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return sub, names
}

func versionOf(t *testing.T, name string) int {
	t.Helper()
	num, _, _ := strings.Cut(name, "_")
	v, err := strconv.Atoi(num)
	if err != nil {
		t.Fatalf("migration %q has no number", name)
	}
	return v
}

func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite3", "file:"+path+"?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return raw
}

func olderDB(t *testing.T, path string) int {
	t.Helper()
	sub, names := migrations(t)
	older := fstest.MapFS{}
	for _, name := range names[:len(names)-1] {
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	raw := rawDB(t, path)
	if err := db.MigrateFS(t.Context(), raw, older); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	return versionOf(t, names[len(names)-2])
}

func schemaOf(t *testing.T, path string) int {
	t.Helper()
	var v int
	if err := rawDB(t, path).QueryRowContext(t.Context(), `SELECT max(version) FROM schema_migration`).Scan(&v); err != nil {
		t.Fatalf("schema of %s: %v", path, err)
	}
	return v
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func closeDB(t *testing.T, d *db.DB) {
	t.Helper()
	if err := d.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func writeCopies(t *testing.T, dir string, times map[string]time.Time) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, at := range times {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenCopiesBeforeMigrating(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	schema := olderDB(t, path)
	copies := filepath.Join(dir, db.CopiesDir)
	// What a copy stopped by a crash leaves.
	writeCopies(t, copies, map[string]time.Time{"kazari-0001.db.part": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})

	d, err := db.Open(t.Context(), path, db.Options{})
	if err != nil {
		t.Fatalf("Open(older database): %v", err)
	}
	if d.CopiedAt().IsZero() {
		t.Error("CopiedAt after migrating is zero, want the copy's time")
	}
	closeDB(t, d)
	want := fmt.Sprintf("kazari-%04d.db", schema)
	if diff := cmp.Diff([]string{want}, dirNames(t, copies)); diff != "" {
		t.Errorf("copies after migrating (-want +got):\n%s", diff)
	}
	copied := filepath.Join(copies, want)
	if got := schemaOf(t, copied); got != schema {
		t.Errorf("schema of the copy = %d, want %d", got, schema)
	}
	if fi, err := os.Stat(copied); err != nil {
		t.Errorf("Stat(copy): %v", err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Errorf("copy mode = %v, want 0600", fi.Mode().Perm())
	}

	d, err = db.Open(t.Context(), path, db.Options{})
	if err != nil {
		t.Fatalf("Open(migrated database): %v", err)
	}
	closeDB(t, d)
	if diff := cmp.Diff([]string{want}, dirNames(t, copies)); diff != "" {
		t.Errorf("copies after opening a migrated database (-want +got):\n%s", diff)
	}
}

func TestOpenNewDatabaseTakesNoCopy(t *testing.T) {
	dir := t.TempDir()
	d := openDB(t, filepath.Join(dir, "kazari.db"))
	if _, err := os.Stat(filepath.Join(dir, db.CopiesDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat(%s) after creating a database = %v, want it absent", db.CopiesDir, err)
	}
	if at := d.CopiedAt(); !at.IsZero() {
		t.Errorf("CopiedAt without copies = %v, want zero", at)
	}
}

func TestOpenFailsWithoutCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	schema := olderDB(t, path)
	if err := os.WriteFile(filepath.Join(dir, db.CopiesDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if d, err := db.Open(t.Context(), path, db.Options{}); err == nil {
		closeDB(t, d)
		t.Fatal("Open migrated a database it could not copy")
	}
	if got := schemaOf(t, path); got != schema {
		t.Errorf("schema after a failed copy = %d, want %d, as it was", got, schema)
	}
}

// The copy just written stays whatever the times of the others: a clock set back
// would otherwise leave the migration without its way back.
func TestOpenKeepsTwoCopies(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	schema := olderDB(t, path)
	copies := filepath.Join(dir, db.CopiesDir)
	writeCopies(t, copies, map[string]time.Time{
		"kazari-9001.db": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		"kazari-9002.db": time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		"kazari-9003.db": time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
		"notes.txt":      time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})

	openDB(t, path)
	want := []string{fmt.Sprintf("kazari-%04d.db", schema), "kazari-9002.db", "notes.txt"}
	if diff := cmp.Diff(want, dirNames(t, copies)); diff != "" {
		t.Errorf("copies after migrating (-want +got):\n%s", diff)
	}
}

func TestOpenRefusesNewerSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	_, names := migrations(t)
	known := versionOf(t, names[len(names)-1])
	d := openDB(t, path)
	if _, err := d.ExecContext(t.Context(), `INSERT INTO schema_migration (version, name, applied_at) VALUES (?, 'from_a_newer_release.sql', 1)`, known+1); err != nil {
		t.Fatal(err)
	}
	closeDB(t, d)

	_, err := db.Open(t.Context(), path, db.Options{})
	var newer *db.NewerSchemaError
	if !errors.As(err, &newer) || *newer != (db.NewerSchemaError{Schema: known + 1, Known: known}) {
		t.Fatalf("Open(newer database) = %v, want a NewerSchemaError for %d over %d without a copy", err, known+1, known)
	}

	copies := filepath.Join(dir, db.CopiesDir)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	name := func(v int) string { return fmt.Sprintf("kazari-%04d.db", v) }
	// After a skipped release: this one migrates the older copy forward, and cannot open the newer.
	writeCopies(t, copies, map[string]time.Time{name(known - 1): at, name(known + 1): at.Add(time.Hour)})
	_, err = db.Open(t.Context(), path, db.Options{})
	if want := filepath.Join(copies, name(known-1)); !errors.As(err, &newer) || newer.Copy != want || !newer.CopiedAt.Equal(at) {
		t.Errorf("Open(newer database) beside an older copy = %v, want a NewerSchemaError naming %s from %v", err, want, at)
	}

	writeCopies(t, copies, map[string]time.Time{name(known): at})
	_, err = db.Open(t.Context(), path, db.Options{})
	if want := filepath.Join(copies, name(known)); !errors.As(err, &newer) || newer.Copy != want {
		t.Errorf("Open(newer database) beside its copy = %v, want a NewerSchemaError naming %s", err, want)
	}
}
