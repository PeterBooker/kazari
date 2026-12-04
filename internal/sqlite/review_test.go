package sqlite_test

import (
	"testing"

	"github.com/PeterBooker/kazari/internal/review/storetest"
	"github.com/PeterBooker/kazari/internal/sqlite"
)

func TestReviewStoreConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) storetest.Stores {
		t.Helper()
		db := openArtifactTestDB(t)
		arts := sqlite.NewArtifactStore(db)
		return storetest.Stores{
			Review: sqlite.NewReviewStore(db), Artifacts: arts, Links: arts,
			User: func(handle string) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(),
					`INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, 0)`, handle); err != nil {
					t.Fatalf("create user %s: %v", handle, err)
				}
			},
		}
	})
}
