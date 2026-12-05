package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/PeterBooker/kazari/internal/sqlite"
)

func openArtifactTestDB(t *testing.T) *sqlite.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.db")
	sqlite.EmptyDB.Copy(t, path)
	db, err := sqlite.Open(context.Background(), path, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
