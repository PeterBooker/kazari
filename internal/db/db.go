// Package db opens the one SQLite database, migrates it and holds what every
// feature's queries share: transactions, time encoding, row scanning and the
// span of a store method. It holds no feature's SQL; migrations are one ordered list here.
package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/ncruces/go-sqlite3"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/instrument"
)

type DB struct {
	pool     *sql.DB
	tracer   trace.Tracer
	copiedAt time.Time

	// Writers queue here and not in SQLite's busy handler, where each holds
	// a connection while it waits: as many waiting writers as the pool has
	// connections would leave none for a read.
	write chan struct{}

	mu    sync.RWMutex
	stmts map[string]*sql.Stmt
}

// Prepared returns query prepared for the life of the pool, preparing it the
// first time it is asked for: for a statement run often enough that parsing
// it on every call would cost more than running it. Every distinct text stays
// prepared until Close, so query is a constant, never text built per call.
func (d *DB) Prepared(ctx context.Context, query string) (*sql.Stmt, error) {
	d.mu.RLock()
	stmt := d.stmts[query]
	d.mu.RUnlock()
	if stmt != nil {
		return stmt, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if stmt := d.stmts[query]; stmt != nil {
		return stmt, nil
	}
	stmt, err := d.pool.PrepareContext(ctx, query) //nolint:sqlclosecheck // Close closes it
	if err != nil {
		return nil, err
	}
	if d.stmts == nil {
		d.stmts = map[string]*sql.Stmt{}
	}
	d.stmts[query] = stmt
	return stmt, nil
}

// Close closes the statements Prepared made, then the pool.
func (d *DB) Close() error {
	d.mu.Lock()
	stmts := d.stmts
	d.stmts = nil
	d.mu.Unlock()
	errs := make([]error, 0, len(stmts)+1)
	for _, stmt := range stmts {
		errs = append(errs, stmt.Close())
	}
	return errors.Join(append(errs, d.pool.Close())...)
}

// ExecContext is a write outside a transaction, so it takes its turn among the writers.
func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := d.lock(ctx); err != nil {
		return nil, err
	}
	defer d.unlock()
	return d.pool.ExecContext(ctx, query, args...)
}

func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return d.pool.QueryContext(ctx, query, args...)
}

func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.pool.QueryRowContext(ctx, query, args...)
}

// lock waits as long as SQLite waits for its own lock and fails with the
// same error, so a write started inside a transaction's fn still fails
// rather than wait for the transaction it is part of.
func (d *DB) lock(ctx context.Context) error {
	select {
	case d.write <- struct{}{}:
		return nil
	default:
	}
	wait := time.NewTimer(busyTimeout)
	defer wait.Stop()
	select {
	case d.write <- struct{}{}:
		return nil
	case <-wait.C:
		return sqlite3.BUSY
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *DB) unlock() { <-d.write }

// Op starts one span per store method, not per statement. code names an
// expected error; nil leaves that to errcode. Callers defer a closure that
// passes err by value: &err would move it to the heap on every call.
func (d *DB) Op(ctx context.Context, pkg, name string, code func(error) string) (context.Context, func(error)) {
	if d.tracer == nil || !trace.SpanFromContext(ctx).IsRecording() {
		return ctx, endNothing
	}
	store, method, _ := strings.Cut(name, ".")
	ctx, span := d.tracer.Start(ctx, name,
		trace.WithAttributes(semconv.CodeFunctionName(pkg+".(*"+store+")."+method)))
	return ctx, func(err error) { instrument.End(span, err, errorCode(err, code)) }
}

func endNothing(error) {}

func errorCode(err error, code func(error) string) string {
	switch {
	case err == nil:
		return ""
	case errcode.CodeOf(err) != "":
		return errcode.CodeOf(err)
	case code != nil:
		if c := code(err); c != "" {
			return c
		}
	}
	return instrument.CodeInternal
}

type Beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// InTx takes the write lock as it begins (_txlock=immediate), so fn never
// fails part way when another writer commits first.
func InTx(ctx context.Context, d *DB, fn func(tx *sql.Tx) error) error {
	if err := d.lock(ctx); err != nil {
		return err
	}
	defer d.unlock()
	return runTx(ctx, d.pool, nil, fn)
}

// ReadTx is a deferred, query-only transaction: one snapshot that neither
// waits for a writer nor holds one up.
func ReadTx(ctx context.Context, d *DB, fn func(tx *sql.Tx) error) error {
	return runTx(ctx, d.pool, &sql.TxOptions{ReadOnly: true}, fn)
}

func runTx(ctx context.Context, b Beginner, opts *sql.TxOptions, fn func(tx *sql.Tx) error) (err error) {
	tx, err := b.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
			return
		}
		err = tx.Commit()
	}()
	return fn(tx)
}

type Scanner interface {
	Scan(dest ...any) error
}

// Collect takes the query's error too and closes rows on every path.
func Collect[T any](rows *sql.Rows, err error, scan func(Scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return out, nil
}

func Fill[T any](scan func(Scanner, *T) error) func(Scanner) (T, error) {
	return func(row Scanner) (T, error) {
		var v T
		err := scan(row, &v)
		return v, err
	}
}

func Scalar[T any](row Scanner) (T, error) {
	var v T
	err := row.Scan(&v)
	return v, err
}

func Duplicate(err error) bool {
	return errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) || errors.Is(err, sqlite3.CONSTRAINT_PRIMARYKEY)
}

// Timestamps are INTEGER unix nanoseconds: they compare in SQL and round-trip exactly.

func Nanos(t time.Time) int64 { return t.UnixNano() }

func Time(n int64) time.Time { return time.Unix(0, n).UTC() }

func NullNanos(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.UnixNano(), Valid: true}
}

func PtrTime(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := Time(n.Int64)
	return &t
}
