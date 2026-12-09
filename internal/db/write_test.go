package db_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
)

const insertUser = `INSERT INTO user (handle, role, created_at) VALUES (?, 'member', 1)`

// holdWriteLock takes SQLite's write lock on a handle of its own, as another process does.
func holdWriteLock(t *testing.T, path string) (release func()) {
	t.Helper()
	other, err := sql.Open("sqlite3", "file:"+path+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	tx, err := other.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("the write lock on a second handle: %v", err)
	}
	return func() {
		t.Helper()
		if err := tx.Rollback(); err != nil {
			t.Errorf("releasing the write lock: %v", err)
		}
	}
}

func emptyDB(t *testing.T) (path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "kazari.db")
	db.EmptyDB.Copy(t, path)
	return path
}

func countUsers(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM user`).Scan(&n); err != nil {
		t.Errorf("counting users: %v", err)
	}
	return n
}

// In the bubble a wait for the write lock is the only thing that moves the
// clock, so a read that takes no time waited for no writer.
func TestReadsDoNotWaitBehindWriters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := emptyDB(t)
		d := openDB(t, path)
		const query = `SELECT COUNT(*) FROM user WHERE handle <> ?`
		stmt, err := d.Prepared(ctx, query) //nolint:sqlclosecheck // d.Close closes it
		if err != nil {
			t.Fatalf("Prepared(%q): %v", query, err)
		}
		release := holdWriteLock(t, path)

		const writers = db.MaxOpenConns + 1
		wrote := make(chan error, 2*writers)
		for i := range writers {
			go func() {
				_, err := d.ExecContext(ctx, insertUser, string(rune('a'+i)))
				wrote <- err
			}()
			go func() {
				wrote <- db.InTx(ctx, d, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, insertUser, string(rune('A'+i)))
					return err
				})
			}()
		}
		synctest.Wait()

		began := time.Now()
		var n int
		if err := d.QueryRowContext(ctx, query, "").Scan(&n); err != nil || n != 0 {
			t.Errorf("QueryRowContext behind %d writers = %d, %v; want 0", 2*writers, n, err)
		}
		if err := stmt.QueryRowContext(ctx, "").Scan(&n); err != nil || n != 0 {
			t.Errorf("a prepared read behind %d writers = %d, %v; want 0", 2*writers, n, err)
		}
		rows, err := d.QueryContext(ctx, query, "")
		if counts, err := db.Collect(rows, err, db.Scalar[int]); err != nil || len(counts) != 1 {
			t.Errorf("QueryContext behind %d writers = %v, %v; want one row", 2*writers, counts, err)
		}
		err = db.ReadTx(ctx, d, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, query, "").Scan(&n)
		})
		if err != nil || n != 0 {
			t.Errorf("ReadTx behind %d writers = %d, %v; want 0", 2*writers, n, err)
		}
		if waited := time.Since(began); waited != 0 || len(wrote) != 0 {
			t.Errorf("the reads behind %d writers waited %v and %d writers gave up, want no wait and none", 2*writers, waited, len(wrote))
		}

		release()
		for range 2 * writers {
			if err := <-wrote; err != nil {
				t.Errorf("a write that waited for the lock: %v", err)
			}
		}
		if got := countUsers(t, d); got != 2*writers {
			t.Errorf("users after %d writes = %d", 2*writers, got)
		}
	})
}

func TestWaitingWriterLeavesWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := emptyDB(t)
		d := openDB(t, path)
		release := holdWriteLock(t, path)

		first := make(chan error, 1)
		go func() {
			_, err := d.ExecContext(ctx, insertUser, "ana")
			first <- err
		}()
		synctest.Wait()

		for _, write := range []struct {
			name string
			run  func(ctx context.Context) error
		}{
			{"ExecContext", func(ctx context.Context) error {
				_, err := d.ExecContext(ctx, insertUser, "ben")
				return err
			}},
			{"InTx", func(ctx context.Context) error {
				return db.InTx(ctx, d, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, insertUser, "ben")
					return err
				})
			}},
		} {
			gone, cancel := context.WithCancel(ctx)
			left := make(chan error, 1)
			go func() { left <- write.run(gone) }()
			synctest.Wait()
			began := time.Now()
			cancel()
			if err := <-left; !errors.Is(err, context.Canceled) {
				t.Errorf("%s waiting for its turn, its context cancelled: err = %v, want context.Canceled", write.name, err)
			}
			if waited := time.Since(began); waited != 0 {
				t.Errorf("%s left %v after its context was cancelled, want at once", write.name, waited)
			}
		}

		release()
		if err := <-first; err != nil {
			t.Errorf("the write ahead of the cancelled ones: %v", err)
		}
		if _, err := d.ExecContext(ctx, insertUser, "cy"); err != nil {
			t.Errorf("a write after the cancelled ones left: %v", err)
		}
		if got := countUsers(t, d); got != 2 {
			t.Errorf("users = %d, want the 2 whose writes were not cancelled", got)
		}
	})
}

// The transaction holds the turn the write inside it waits for.
func TestWriteInsideTransactionGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		d := openDB(t, emptyDB(t))

		began := time.Now()
		err := db.InTx(ctx, d, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, insertUser, "ana"); err != nil {
				return err
			}
			_, err := d.ExecContext(ctx, insertUser, "ben")
			return err
		})
		if !errors.Is(err, db.ErrBusy) {
			t.Errorf("a write on the pool inside InTx: err = %v, want %v", err, db.ErrBusy)
		}
		if waited := time.Since(began); waited != db.BusyTimeout {
			t.Errorf("a write on the pool inside InTx waited %v, want %v", waited, db.BusyTimeout)
		}

		if _, err := d.ExecContext(ctx, insertUser, "cy"); err != nil {
			t.Errorf("a write after the one that gave up: %v", err)
		}
		if got := countUsers(t, d); got != 1 {
			t.Errorf("users = %d, want 1: the transaction rolled back", got)
		}
	})
}
