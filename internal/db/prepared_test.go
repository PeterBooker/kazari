package db_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/PeterBooker/kazari/internal/db"
)

func TestPreparedPreparesOnce(t *testing.T) {
	ctx := t.Context()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "kazari.db"), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	const query = `SELECT COUNT(*) FROM user WHERE handle = ?`
	first, err := d.Prepared(ctx, query) //nolint:sqlclosecheck // d.Close closes every statement here
	if err != nil {
		t.Fatalf("Prepared(%q): %v", query, err)
	}
	var wg sync.WaitGroup
	stmts := make([]*sql.Stmt, 8)
	errs := make([]error, len(stmts))
	for i := range stmts {
		wg.Go(func() { stmts[i], errs[i] = d.Prepared(ctx, query) }) //nolint:sqlclosecheck // as above
	}
	wg.Wait()
	for i, stmt := range stmts {
		if errs[i] != nil || stmt != first {
			t.Errorf("Prepared(%q) again = %p, %v; want the first statement %p", query, stmt, errs[i], first)
		}
	}
	other, err := d.Prepared(ctx, `SELECT COUNT(*) FROM user`) //nolint:sqlclosecheck // as above
	if err != nil || other == first {
		t.Errorf("Prepared of another query = %p, %v; want a statement of its own", other, err)
	}
	if _, err := d.Prepared(ctx, `SELECT nothing FROM nowhere`); err == nil { //nolint:sqlclosecheck // it fails
		t.Error("Prepared of a query on a missing table succeeded")
	}

	var n int
	if err := first.QueryRowContext(ctx, "ana").Scan(&n); err != nil || n != 0 {
		t.Errorf("the prepared count = %d, %v; want 0", n, err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := first.QueryRowContext(ctx, "ana").Scan(&n); err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the statement after Close: %v, want it closed", err)
	}
}
