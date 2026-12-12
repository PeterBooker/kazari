package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

// OpenReadOnly opens a copy of the database, such as a backup's, to read it as
// it is: no migration runs, and immutable keeps SQLite from writing a journal or
// a lock beside it. The copy must not change while it is open, so this is never
// the database of a running server.
func OpenReadOnly(ctx context.Context, path string) (*DB, error) {
	conn, err := sql.Open("sqlite3", readOnlyURI(path))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open %s: %w", path, err)
	}
	conn.SetMaxOpenConns(1)
	if err := conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("sqlite: open %s: %w", path, err)
	}
	return &DB{pool: conn, write: make(chan struct{}, 1)}, nil
}

// readOnlyURI escapes path, in which SQLite would read #, ? and % as URI syntax.
func readOnlyURI(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/... on Windows
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro&immutable=1"}
	return u.String()
}

// IntegrityCheck returns what SQLite's integrity check finds wrong with the
// database, nothing when it is sound.
func (d *DB) IntegrityCheck(ctx context.Context) ([]string, error) {
	rows, err := d.pool.QueryContext(ctx, `PRAGMA integrity_check`)
	found, err := Collect(rows, err, Scalar[string])
	if err != nil {
		return nil, fmt.Errorf("sqlite: integrity check: %w", err)
	}
	if len(found) == 1 && strings.EqualFold(found[0], "ok") {
		return nil, nil
	}
	return found, nil
}
