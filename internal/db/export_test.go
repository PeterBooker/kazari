package db

import (
	"context"
	"database/sql"
	"io/fs"

	"github.com/ncruces/go-sqlite3"

	"github.com/PeterBooker/kazari/internal/dbtemplate"
)

// EmptyDB is migrated once per package and copied for each test.
var EmptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	d, err := Open(ctx, path, Options{})
	if err != nil {
		return err
	}
	return d.Close()
})

func (d *DB) Pool() *sql.DB { return d.pool }

const BusyTimeout = busyTimeout

var ErrBusy error = sqlite3.BUSY

var MigrationFS = migrationFS

func MigrateFS(ctx context.Context, sdb *sql.DB, fsys fs.FS) error {
	return migrate(ctx, sdb, fsys, "")
}

func MigrateCopying(ctx context.Context, sdb *sql.DB, fsys fs.FS, copies string) error {
	return migrate(ctx, sdb, fsys, copies)
}

const MaxOpenConns = maxOpenConns
