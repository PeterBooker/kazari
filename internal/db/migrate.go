package db

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// noForeignKeys, as a migration's first line, runs it with foreign keys off: SQLite ignores
// PRAGMA foreign_keys in a transaction, and dropping a referenced table with them on deletes its referrers.
const noForeignKeys = "-- kazari:foreign-keys-off"

// Migrate applies pending migrations in numeric order, each in its own transaction.
func Migrate(ctx context.Context, sdb *sql.DB) error {
	sub, err := fs.Sub(migrationFS, "migrations")
	if err != nil {
		return err
	}
	return migrate(ctx, sdb, sub, "")
}

// NewerSchemaError is a database a newer release migrated: this one would misread it.
type NewerSchemaError struct {
	Schema, Known int
	// Copy is the newest copy this release can open, empty when there is none.
	Copy     string
	CopiedAt time.Time
}

func (e *NewerSchemaError) Error() string {
	return fmt.Sprintf("sqlite: the database has schema %d, newer than the %d this release knows: a newer release of Kazari migrated it", e.Schema, e.Known)
}

// migrate takes a subset of files so tests can build an older schema, and an empty copies so they take no copy.
func migrate(ctx context.Context, sdb *sql.DB, fsys fs.FS, copies string) error {
	if _, err := sdb.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migration (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("sqlite: migrate: %w", err)
	}
	rows, err := sdb.QueryContext(ctx, `SELECT version FROM schema_migration`)
	versions, err := Collect(rows, err, Scalar[int])
	if err != nil {
		return fmt.Errorf("sqlite: migrate: %w", err)
	}
	applied := map[int]bool{}
	schema := 0
	for _, v := range versions {
		applied[v] = true
		schema = max(schema, v)
	}

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return err
	}
	type mig struct {
		version int
		name    string
	}
	var migs []mig
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		num, _, ok := strings.Cut(name, "_")
		if !ok {
			return fmt.Errorf("sqlite: migrate: bad migration name %q", name)
		}
		v, err := strconv.Atoi(num)
		if err != nil {
			return fmt.Errorf("sqlite: migrate: bad migration name %q", name)
		}
		migs = append(migs, mig{v, name})
	}
	slices.SortFunc(migs, func(a, b mig) int { return cmp.Compare(a.version, b.version) })

	known := 0
	if len(migs) > 0 {
		known = migs[len(migs)-1].version
	}
	if schema > known {
		e := &NewerSchemaError{Schema: schema, Known: known}
		if copies != "" {
			list, err := listCopies(copies)
			if err != nil {
				return fmt.Errorf("sqlite: migrate: %w", err)
			}
			best := 0
			for _, c := range list {
				if c.schema <= known && c.schema > best {
					best, e.Copy, e.CopiedAt = c.schema, c.path, c.at
				}
			}
		}
		return e
	}

	copied := copies == "" || schema == 0
	for _, m := range migs {
		if applied[m.version] {
			continue
		}
		if !copied {
			if err := copyBefore(ctx, sdb, copies, schema); err != nil {
				return err
			}
			copied = true
		}
		body, err := fs.ReadFile(fsys, m.name)
		if err != nil {
			return err
		}
		if err := apply(ctx, sdb, m.version, m.name, string(body)); err != nil {
			return fmt.Errorf("sqlite: migrate %s: %w", m.name, err)
		}
	}
	return nil
}

// apply records the migration in its transaction. A noForeignKeys migration runs on its own
// connection and commits only if PRAGMA foreign_key_check finds no broken reference.
func apply(ctx context.Context, sdb *sql.DB, version int, name, body string) error {
	run := func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, body); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migration (version, name, applied_at) VALUES (?, ?, ?)`,
			version, name, Nanos(time.Now()))
		return err
	}
	if !strings.HasPrefix(body, noForeignKeys) {
		return runTx(ctx, sdb, nil, run)
	}

	conn, err := sdb.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() {
		// A connection must never go back to the pool with foreign keys
		// off. The pragma does nothing inside an open transaction, so read
		// it back, and discard the connection unless it reads 1.
		bg := context.WithoutCancel(ctx)
		var on int
		_, err := conn.ExecContext(bg, `PRAGMA foreign_keys = ON`)
		if err == nil {
			err = conn.QueryRowContext(bg, `PRAGMA foreign_keys`).Scan(&on)
		}
		if err != nil || on != 1 {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	return runTx(ctx, conn, nil, func(tx *sql.Tx) error {
		if err := run(tx); err != nil {
			return err
		}
		return foreignKeyCheck(ctx, tx)
	})
}

func foreignKeyCheck(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var (
			table, parent string
			rowid         sql.NullInt64
			fkid          int
		)
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return err
		}
		return fmt.Errorf("foreign key check: a row of %s (rowid %d) references a missing row of %s", table, rowid.Int64, parent)
	}
	return rows.Err()
}

const CopiesDir = "pre-migrate"

// keptCopies: the copy before the last upgrade, and the one before it for an upgrade that skipped a release.
const keptCopies = 2

func copyPath(dir string, schema int) string {
	return filepath.Join(dir, fmt.Sprintf("kazari-%04d.db", schema))
}

func copyBefore(ctx context.Context, sdb *sql.DB, dir string, schema int) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("sqlite: copy before migrating: %w", err)
	}
	stale, err := filepath.Glob(filepath.Join(dir, "kazari-*.db.part"))
	if err != nil {
		return fmt.Errorf("sqlite: copy before migrating: %w", err)
	}
	for _, p := range stale {
		if err := os.Remove(p); err != nil {
			return fmt.Errorf("sqlite: copy before migrating: %w", err)
		}
	}
	dst := copyPath(dir, schema)
	part := dst + ".part"
	if _, err := sdb.ExecContext(ctx, `VACUUM INTO ?`, part); err != nil {
		os.Remove(part)
		if errors.Is(err, sqlite3.FULL) {
			return fmt.Errorf("sqlite: copy before migrating to %s: %w; free space there, about the size of the database", dst, err)
		}
		return fmt.Errorf("sqlite: copy before migrating to %s: %w", dst, err)
	}
	// VACUUM INTO does not sync, and the migration that follows commits: the copy must be on disk first.
	err = os.Chmod(part, 0o600)
	if err == nil {
		err = syncFile(part)
	}
	if err != nil {
		os.Remove(part)
		return fmt.Errorf("sqlite: copy before migrating: %w", err)
	}
	if err := os.Rename(part, dst); err != nil {
		return fmt.Errorf("sqlite: copy before migrating: %w", err)
	}
	if err := syncFile(dir); err != nil {
		return fmt.Errorf("sqlite: copy before migrating: %w", err)
	}
	list, err := listCopies(dir)
	if err != nil {
		return fmt.Errorf("sqlite: copy before migrating: %w", err)
	}
	kept := 1
	for _, c := range list {
		if c.path == dst {
			continue
		}
		if kept < keptCopies {
			kept++
			continue
		}
		if err := os.Remove(c.path); err != nil {
			return fmt.Errorf("sqlite: copy before migrating: %w", err)
		}
	}
	return nil
}

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

type dbCopy struct {
	path   string
	schema int
	at     time.Time
}

// listCopies returns the copies in dir, the last written first: after a restore of an
// older backup, the copy before its upgrade has a lower schema than the ones before it.
func listCopies(dir string) ([]dbCopy, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []dbCopy
	for _, e := range entries {
		num, ok := strings.CutPrefix(e.Name(), "kazari-")
		num, ok2 := strings.CutSuffix(num, ".db")
		v, err := strconv.Atoi(num)
		if !ok || !ok2 || err != nil || !e.Type().IsRegular() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, dbCopy{filepath.Join(dir, e.Name()), v, fi.ModTime()})
	}
	slices.SortFunc(out, func(a, b dbCopy) int { return b.at.Compare(a.at) })
	return out, nil
}

func lastCopiedAt(dir string) (time.Time, error) {
	copies, err := listCopies(dir)
	if err != nil || len(copies) == 0 {
		return time.Time{}, err
	}
	return copies[0].at, nil
}
