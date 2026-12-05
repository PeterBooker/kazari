// Package sqlite implements the artifact, user, upload, audit and oauth
// stores on one SQLite database. Every public method owns its transaction.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"

	_ "github.com/ncruces/go-sqlite3/driver"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/signin"
)

const scope = "github.com/PeterBooker/kazari/internal/sqlite"

type Options struct {
	Telemetry instrument.Providers
}

// DB is an open, migrated database.
type DB struct {
	*db.DB
}

func Open(ctx context.Context, path string, o Options) (*DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Set("_txlock", "immediate")
	dsn := "file:" + path + "?" + q.Encode()
	conn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open %s: %w", path, err)
	}
	conn.SetMaxOpenConns(maxOpenConns)
	conn.SetMaxIdleConns(4)
	if err := conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("sqlite: open %s: %w", path, err)
	}
	if err := Migrate(ctx, conn); err != nil {
		conn.Close()
		return nil, err
	}
	out := &DB{DB: db.New(conn, o.Telemetry.Tracer(scope))}
	observePool(o.Telemetry.Meter(scope), conn)
	return out, nil
}

const maxOpenConns = 8

// VacuumInto writes a compacted copy of the database to path, which must
// not exist. The copy is one consistent snapshot, taken while other
// connections go on reading and writing.
func (d *DB) VacuumInto(ctx context.Context, path string) (err error) {
	ctx, end := d.op(ctx, "DB.VacuumInto")
	defer func() { end(err) }()
	if _, err := d.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return fmt.Errorf("sqlite: vacuum into %s: %w", path, err)
	}
	return nil
}

// observePool reports sql.DBStats at each collection.
func observePool(m metric.Meter, db *sql.DB) {
	count := instrument.Handle(m.Int64ObservableUpDownCounter("db.client.connection.count",
		metric.WithUnit("{connection}"), metric.WithDescription("The number of connections that are currently in state described by the state attribute.")))
	limit := instrument.Handle(m.Int64ObservableUpDownCounter("db.client.connection.max",
		metric.WithUnit("{connection}"), metric.WithDescription("The maximum number of open connections allowed.")))
	pool := semconv.DBClientConnectionPoolName("kazari.db")
	idle := metric.WithAttributes(pool, semconv.DBClientConnectionStateIdle)
	used := metric.WithAttributes(pool, semconv.DBClientConnectionStateUsed)
	poolOnly := metric.WithAttributes(pool)
	_ = instrument.Handle(m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		st := db.Stats()
		o.ObserveInt64(count, int64(st.Idle), idle)
		o.ObserveInt64(count, int64(st.InUse), used)
		o.ObserveInt64(limit, int64(st.MaxOpenConnections), poolOnly)
		return nil
	}, count, limit))
}

func (d *DB) op(ctx context.Context, name string) (context.Context, func(error)) {
	return d.Op(ctx, scope, name, errorCode)
}

// errorCode names the expected outcomes of the stores that are not errcode errors.
func errorCode(err error) string {
	switch {
	case errors.Is(err, oauth.ErrNotFound), errors.Is(err, signin.ErrNotFound):
		return errcode.NotFound
	case errors.Is(err, oauth.ErrCodeUsed), errors.Is(err, signin.ErrCodeUsed):
		return errcode.InvalidArgument
	}
	return ""
}
