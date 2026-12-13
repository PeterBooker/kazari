package db_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/PeterBooker/kazari/internal/db"
)

func TestOpenReadOnly(t *testing.T) {
	ctx := t.Context()
	live := openDB(t, emptyDB(t))
	if _, err := live.ExecContext(ctx, insertUser, "ana"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	if err := live.VacuumInto(ctx, path); err != nil {
		t.Fatal(err)
	}

	d, err := db.OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatalf("OpenReadOnly(%q): %v", path, err)
	}
	defer d.Close()
	if got := countUsers(t, d); got != 1 {
		t.Errorf("users = %d, want 1", got)
	}
	problems, err := d.IntegrityCheck(ctx)
	if err != nil || problems != nil {
		t.Errorf("IntegrityCheck of a sound copy = %q, %v, want nothing", problems, err)
	}
	if _, err := d.ExecContext(ctx, insertUser, "ben"); err == nil {
		t.Error("a write to a database opened read-only = nil error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"kazari.db"}) {
		t.Errorf("files beside the copy = %q, want only kazari.db: no journal, no lock", names)
	}
}

func TestOpenReadOnlyMigratesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(t.Context(), `CREATE TABLE t (a INTEGER)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	d, err := db.OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatalf("OpenReadOnly(%q): %v", path, err)
	}
	defer d.Close()
	var tables int
	if err := d.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 1 {
		t.Errorf("tables after OpenReadOnly = %d, want the 1 the file had", tables)
	}
}

func TestIntegrityCheckFindsDamage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "damaged.db")
	raw, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// An index whose definition no longer matches its entries: the damage a
	// torn write leaves, made without depending on the file's layout.
	for _, q := range []string{
		`CREATE TABLE t (a INTEGER, b INTEGER)`,
		`CREATE INDEX t_a ON t (a)`,
		`INSERT INTO t VALUES (1, 10), (2, 20), (3, 30)`,
		`PRAGMA writable_schema = ON`,
		`UPDATE sqlite_schema SET sql = 'CREATE INDEX t_a ON t (b)' WHERE name = 't_a'`,
	} {
		if _, err := raw.ExecContext(t.Context(), q); err != nil {
			raw.Close()
			t.Fatalf("%s: %v", q, err)
		}
	}
	raw.Close()

	d, err := db.OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatalf("OpenReadOnly(%q): %v", path, err)
	}
	defer d.Close()
	problems, err := d.IntegrityCheck(t.Context())
	if err != nil || len(problems) == 0 {
		t.Errorf("IntegrityCheck of a damaged index = %q, %v, want problems", problems, err)
	}
}

// A path is a file name, not URI text: #, ? and % in it name the file they spell.
func TestOpenReadOnlyPathIsNoURI(t *testing.T) {
	ctx := t.Context()
	live := openDB(t, emptyDB(t))
	if _, err := live.ExecContext(ctx, insertUser, "ana"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	for _, name := range []string{"a#b", "a?mode=rwc&b", "a%41b", "a b"} {
		root := t.TempDir()
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("mkdir %q: %v", name, err)
		}
		path := filepath.Join(dir, "kazari.db")
		if err := live.VacuumInto(ctx, path); err != nil {
			t.Fatalf("VacuumInto(%q): %v", path, err)
		}
		d, err := db.OpenReadOnly(ctx, path)
		if err != nil {
			t.Errorf("OpenReadOnly(%q): %v", path, err)
			continue
		}
		if got := countUsers(t, d); got != 1 {
			t.Errorf("users in %q = %d, want 1", path, got)
		}
		d.Close()
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatalf("read %s: %v", root, err)
		}
		if len(entries) != 1 || entries[0].Name() != name {
			t.Errorf("OpenReadOnly(%q) left %v beside %q, want nothing", path, entries, name)
		}
	}
}
