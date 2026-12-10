package db_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
)

func TestVacuumInto(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d, err := db.Open(ctx, filepath.Join(dir, "kazari.db"), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	insert := func(handle string) {
		t.Helper()
		if _, err := d.ExecContext(ctx, `INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, ?)`,
			handle, time.Now().UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	insert("ana")

	path := filepath.Join(dir, "copy.db")
	if err := d.VacuumInto(ctx, path); err != nil {
		t.Fatal(err)
	}
	insert("ben")

	// Opening the copy migrates nothing: it carries schema_migration too.
	copied, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	var handles int
	if err := copied.QueryRowContext(ctx, `SELECT COUNT(*) FROM user`).Scan(&handles); err != nil {
		t.Fatal(err)
	}
	if handles != 1 {
		t.Errorf("users in the copy = %d, want the 1 that existed when it was taken", handles)
	}
	var handle string
	if err := copied.QueryRowContext(ctx, `SELECT handle FROM user`).Scan(&handle); err != nil || handle != "ana" {
		t.Errorf("handle in the copy = %q, %v", handle, err)
	}

	if err := d.VacuumInto(ctx, path); err == nil {
		t.Error("VacuumInto over an existing file = nil error")
	}
}

// A backup is as long as the database is large: it must neither wait for a
// write in progress nor take a writer's turn, in the bubble by taking no time.
func TestVacuumIntoDoesNotWaitForWriters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := emptyDB(t)
		d := openDB(t, path)
		if _, err := d.ExecContext(ctx, insertUser, "ana"); err != nil {
			t.Fatal(err)
		}

		release := make(chan struct{})
		wrote := make(chan error, 2)
		go func() {
			wrote <- db.InTx(ctx, d, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, insertUser, "ben")
				<-release
				return err
			})
		}()
		synctest.Wait()
		go func() {
			_, err := d.ExecContext(ctx, insertUser, "cy")
			wrote <- err
		}()
		synctest.Wait()

		began := time.Now()
		path = filepath.Join(filepath.Dir(path), "copy.db")
		if err := d.VacuumInto(ctx, path); err != nil {
			t.Errorf("VacuumInto during a write transaction: %v", err)
		}
		if waited := time.Since(began); waited != 0 || len(wrote) != 0 {
			t.Errorf("VacuumInto during a write transaction waited %v and %d writes ended, want no wait and none", waited, len(wrote))
		}
		close(release)
		for range 2 {
			if err := <-wrote; err != nil {
				t.Errorf("a write around VacuumInto: %v", err)
			}
		}

		copied := openDB(t, path)
		if got := countUsers(t, copied); got != 1 {
			t.Errorf("users in the copy = %d, want the 1 committed when it was taken", got)
		}
		if got := countUsers(t, d); got != 3 {
			t.Errorf("users after the writes = %d, want 3", got)
		}
	})
}
