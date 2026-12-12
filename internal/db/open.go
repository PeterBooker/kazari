package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"

	"github.com/PeterBooker/kazari/internal/instrument"
)

// The spans and pool metrics keep the scope they were first published under,
// which dashboards and alerts filter on.
const scope = "github.com/PeterBooker/kazari/internal/sqlite"

type Options struct {
	Telemetry instrument.Providers
}

// Open returns the database at path with every migration applied. Before it
// migrates a database that has a schema, it copies it to CopiesDir beside it.
func Open(ctx context.Context, path string, o Options) (*DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout("+strconv.FormatInt(busyTimeout.Milliseconds(), 10)+")")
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
	// A connection closed on its return is opened again for the next burst
	// of reads, which costs each of them the time of hundreds of reads.
	conn.SetMaxIdleConns(maxOpenConns)
	if err := conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("sqlite: open %s: %w", path, err)
	}
	copies := filepath.Join(filepath.Dir(path), CopiesDir)
	sub, err := fs.Sub(migrationFS, "migrations")
	if err == nil {
		err = migrate(ctx, conn, sub, copies)
	}
	var copiedAt time.Time
	if err == nil {
		copiedAt, err = lastCopiedAt(copies)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	out := &DB{pool: conn, tracer: o.Telemetry.Tracer(scope), write: make(chan struct{}, 1), copiedAt: copiedAt}
	observePool(o.Telemetry.Meter(scope), conn)
	return out, nil
}

const maxOpenConns = 8

// busyTimeout is how long a write waits for another to finish, in this
// process or outside it, before it fails with SQLITE_BUSY.
const busyTimeout = 5 * time.Second

// CopiedAt is when the last copy in CopiesDir was written, zero when there is none.
func (d *DB) CopiedAt() time.Time { return d.copiedAt }

// VacuumInto writes a compacted copy of the database to path, which must
// not exist. The copy is one consistent snapshot, taken while other
// connections go on reading and writing.
func (d *DB) VacuumInto(ctx context.Context, path string) (err error) {
	ctx, end := d.Op(ctx, scope, "DB.VacuumInto", nil)
	defer func() { end(err) }()
	// It only reads this database, so it takes no turn among the writers
	// and holds none of them up for the length of a backup.
	if _, err := d.pool.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return fmt.Errorf("sqlite: vacuum into %s: %w", path, err)
	}
	return nil
}

// observePool reports sql.DBStats at each collection.
func observePool(m metric.Meter, conn *sql.DB) {
	count := instrument.Handle(m.Int64ObservableUpDownCounter("db.client.connection.count",
		metric.WithUnit("{connection}"), metric.WithDescription("The number of connections that are currently in state described by the state attribute.")))
	limit := instrument.Handle(m.Int64ObservableUpDownCounter("db.client.connection.max",
		metric.WithUnit("{connection}"), metric.WithDescription("The maximum number of open connections allowed.")))
	pool := semconv.DBClientConnectionPoolName("kazari.db")
	idle := metric.WithAttributes(pool, semconv.DBClientConnectionStateIdle)
	used := metric.WithAttributes(pool, semconv.DBClientConnectionStateUsed)
	poolOnly := metric.WithAttributes(pool)
	_ = instrument.Handle(m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		st := conn.Stats()
		o.ObserveInt64(count, int64(st.Idle), idle)
		o.ObserveInt64(count, int64(st.InUse), used)
		o.ObserveInt64(limit, int64(st.MaxOpenConnections), poolOnly)
		return nil
	}, count, limit))
}
