package db

import (
	"context"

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

var (
	MigrationFS = migrationFS
	MigrateFS   = migrate
)

const MaxOpenConns = maxOpenConns
