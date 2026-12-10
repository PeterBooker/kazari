package artifact_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
)

// The garbage collector's query starts at its cursor and reads the blobs old
// enough to collect, in the index's order: not the whole table, nor the blobs
// before the cursor again.
func TestUnreferencedBlobsPlan(t *testing.T) {
	ctx := t.Context()
	db, err := db.Open(ctx, filepath.Join(t.TempDir(), "kazari.db"), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	all := queryPlan(t, db, artifact.UnreferencedBlobsQuery, 0, 0, "", 10)
	if !strings.Contains(all, "SEARCH b USING COVERING INDEX blob_created ((created_at,hash)>(?,?) AND created_at<?)") ||
		strings.Contains(all, "SCAN b") || strings.Contains(all, "TEMP B-TREE") {
		t.Errorf("plan of UnreferencedBlobs =\n%s\nwant a search of blob_created from the cursor that gives the order", all)
	}
}

// queryPlan is the plan's lines, one below the other.
func queryPlan(t *testing.T, d *db.DB, query string, args ...any) string {
	t.Helper()
	rows, err := d.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n")
}

// A list is a page of the newest artifacts: it reads them in artifact_updated's order
// and stops, or starts from the few the viewer had a hand in, and never sorts every one.
func TestListPlan(t *testing.T) {
	d, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "kazari.db"), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	const (
		newest = "SCAN a USING INDEX artifact_updated"
		theirs = "SEARCH aa USING COVERING INDEX artifact_actor_user (user_id=?)"
		sorted = "TEMP B-TREE FOR ORDER BY"
	)
	tests := []struct {
		name string
		q    artifact.ListQuery
		want string
		not  string
	}{
		{"what a member sees", artifact.ListQuery{Viewer: "alice"}, newest, sorted},
		{"every artifact", artifact.ListQuery{All: true}, newest, sorted},
		{"the bin", artifact.ListQuery{All: true, Deleted: "only"}, newest, sorted},
		{"a later page", artifact.ListQuery{Viewer: "alice", Cursor: "eyJ1IjoxLCJpIjoxfQ"}, "artifact_updated", sorted},
		{"what the viewer had a hand in", artifact.ListQuery{Viewer: "alice", Mine: "any"}, theirs, "SCAN a"},
		{"what the viewer created", artifact.ListQuery{Viewer: "alice", Mine: "created"}, "artifact_actor_user", "SCAN a"},
		// One read of the table and a sort, not a row at a time through the index.
		{"a search", artifact.ListQuery{Viewer: "alice", Search: "report"}, sorted, "artifact_updated"},
		{"a key's slugs", artifact.ListQuery{Viewer: "alice", Slugs: []string{"docs-*"}}, sorted, "artifact_updated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query, args, err := artifact.ListStatement(tt.q)
			if err != nil {
				t.Fatal(err)
			}
			plan := queryPlan(t, d, query, args...)
			if !strings.Contains(plan, tt.want) || strings.Contains(plan, tt.not) {
				t.Errorf("plan of List(%+v) =\n%s\nwant %q and no %q", tt.q, plan, tt.want, tt.not)
			}
		})
	}
}
