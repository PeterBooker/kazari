package db_test

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"github.com/PeterBooker/kazari/internal/db"
)

func TestIdleConnectionsStayOpen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "kazari.db")
	db.EmptyDB.Copy(t, path)
	d := openDB(t, path)

	const readers = db.MaxOpenConns
	var reading, done sync.WaitGroup
	release := make(chan struct{})
	errs := make([]error, readers)
	for i := range errs {
		reading.Add(1)
		done.Go(func() {
			began := false
			errs[i] = db.ReadTx(ctx, d, func(tx *sql.Tx) error {
				began = true
				reading.Done()
				<-release
				var n int
				return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user`).Scan(&n)
			})
			if !began {
				reading.Done()
			}
		})
	}
	reading.Wait()
	close(release)
	done.Wait()
	for _, err := range errs {
		if err != nil {
			t.Errorf("ReadTx among %d at once: %v", readers, err)
		}
	}

	st := d.Pool().Stats()
	if st.MaxIdleClosed != 0 || st.Idle != readers {
		t.Errorf("after %d reads at once: %d connections closed on their return and %d idle, want 0 and %d",
			readers, st.MaxIdleClosed, st.Idle, readers)
	}
}
