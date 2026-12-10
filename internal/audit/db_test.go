package audit_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/units"
)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

func openAuditDB(t *testing.T) *db.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(context.Background(), path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func auditTestStore(t *testing.T) *audit.Log {
	t.Helper()
	return audit.NewLog(openAuditDB(t))
}

func TestAuditStoreRecordList(t *testing.T) {
	ctx := context.Background()
	s := auditTestStore(t)
	t0 := time.Date(2026, 10, 24, 12, 0, 0, 5, time.UTC)
	events := []audit.Event{
		{At: t0, Actor: "alice", Action: audit.ArtifactCreate, Slug: "demo", Details: map[string]string{"version": "1"}},
		{At: t0.Add(time.Minute), Actor: "bob", Action: audit.ArtifactUpdate, Slug: "demo"},
		{At: t0.Add(2 * time.Minute), Actor: "alice", Action: audit.ArtifactCreate, Slug: "other"},
		{At: t0.Add(3 * time.Minute), Actor: "scheduler", Action: audit.ArtifactStale, Slug: "demo",
			Details: map[string]string{"reason": `quoted "value"`, "b": "2"}},
	}
	for _, e := range events {
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		q    audit.Query
		want []int // indexes into events, newest first
	}{
		{"all", audit.Query{}, []int{3, 2, 1, 0}},
		{"slug", audit.Query{Slug: "demo"}, []int{3, 1, 0}},
		{"actor", audit.Query{Actor: "alice"}, []int{2, 0}},
		{"since inclusive", audit.Query{Since: t0.Add(time.Minute)}, []int{3, 2, 1}},
		{"combined", audit.Query{Since: t0.Add(time.Minute), Slug: "demo", Actor: "bob"}, []int{1}},
		{"no match", audit.Query{Actor: "nobody"}, nil},
		{"until exclusive", audit.Query{Until: t0.Add(2 * time.Minute)}, []int{1, 0}},
		{"since and until", audit.Query{Since: t0.Add(time.Minute), Until: t0.Add(3 * time.Minute)}, []int{2, 1}},
		{"action", audit.Query{Actions: []string{audit.ArtifactCreate}}, []int{2, 0}},
		{"actions", audit.Query{Actions: []string{audit.ArtifactUpdate, audit.ArtifactStale}}, []int{3, 1}},
		{"action prefix", audit.Query{Actions: []string{"artifact."}}, []int{3, 2, 1, 0}},
		{"action prefix reads no wildcard", audit.Query{Actions: []string{"artifact_"}, Slug: "demo"}, nil},
		{"a name is not a prefix", audit.Query{Actions: []string{"artifact"}}, nil},
		{"action and actor", audit.Query{Actions: []string{"artifact."}, Actor: "alice", Slug: "other"}, []int{2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, err := s.List(ctx, tt.q)
			if err != nil {
				t.Fatal(err)
			}
			var want []audit.Event
			for _, i := range tt.want {
				want = append(want, events[i])
			}
			if diff := cmp.Diff(want, page.Events, cmpopts.IgnoreFields(audit.Event{}, "ID")); diff != "" {
				t.Errorf("List (-want +got):\n%s", diff)
			}
			if page.NextCursor != "" {
				t.Errorf("NextCursor = %q on a single page", page.NextCursor)
			}
			for _, e := range page.Events {
				if e.ID == 0 {
					t.Errorf("event %s has no ID", e.Action)
				}
			}
		})
	}
}

func TestAuditStoreRecordAfterTheRequestEnded(t *testing.T) {
	s := auditTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Record(ctx, audit.Event{Actor: "alice", Action: audit.ArtifactDelete, Slug: "demo"}); err != nil {
		t.Errorf("Record on a cancelled context: %v", err)
	}
	page, err := s.List(context.Background(), audit.Query{Slug: "demo"})
	if err != nil || len(page.Events) != 1 {
		t.Errorf("List after Record on a cancelled context = %+v, %v; want the event", page, err)
	}
}

func TestAuditStoreListPages(t *testing.T) {
	ctx := context.Background()
	s := auditTestStore(t)
	t0 := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	// i/3 gives groups of three the same time, to exercise the tie-break.
	for i := range 11 {
		action := audit.ArtifactUpdate
		if i%2 == 0 {
			action = audit.KeyIssue
		}
		e := audit.Event{At: t0.Add(time.Duration(i/3) * time.Minute), Actor: "alice", Action: action, Slug: "demo"}
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []audit.Query{{}, {Actions: []string{"key."}}, {Since: t0.Add(time.Minute), Until: t0.Add(3 * time.Minute)}} {
		q.Limit = 1000
		full, err := s.List(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if full.NextCursor != "" {
			t.Fatalf("full listing has cursor %q", full.NextCursor)
		}
		for _, limit := range []int{1, 2, 3, len(full.Events)} {
			var got []audit.Event
			q.Limit, q.Cursor = limit, ""
			for pages := 0; ; pages++ {
				if pages > 20 {
					t.Fatalf("limit %d: paging does not end", limit)
				}
				page, err := s.List(ctx, q)
				if err != nil {
					t.Fatal(err)
				}
				if len(page.Events) > limit {
					t.Fatalf("limit %d: page of %d", limit, len(page.Events))
				}
				got = append(got, page.Events...)
				if page.NextCursor == "" {
					break
				}
				q.Cursor = page.NextCursor
			}
			if diff := cmp.Diff(full.Events, got); diff != "" {
				t.Errorf("limit %d: pages differ from the full listing (-full +paged):\n%s", limit, diff)
			}
		}
	}
}

func TestAuditStoreListInvalid(t *testing.T) {
	ctx := context.Background()
	s := auditTestStore(t)
	for _, q := range []audit.Query{
		{Cursor: "not a cursor!"},
		{Cursor: "e30"},
		{Actions: []string{""}},
		{Actions: []string{"."}},
		{Actions: make([]string, audit.MaxActions+1)},
	} {
		if _, err := s.List(ctx, q); !errors.Is(err, audit.ErrInvalidQuery) {
			t.Errorf("List(%+v) = %v, want ErrInvalidQuery", q, err)
		}
	}
}

func TestAuditStoreRecordStampsTime(t *testing.T) {
	ctx := context.Background()
	s := auditTestStore(t)
	before := time.Now()
	if err := s.Record(ctx, audit.Event{Actor: "admin", Action: audit.UserCreate}); err != nil {
		t.Fatal(err)
	}
	page, err := s.List(ctx, audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if got := page.Events; len(got) != 1 || got[0].At.Before(before) || got[0].Details != nil {
		t.Fatalf("List = %+v, want one event stamped after %v with nil details", got, before)
	}
}

func TestAuditStoreListLimits(t *testing.T) {
	ctx := context.Background()
	d := openAuditDB(t)
	s := audit.NewLog(d)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Direct inserts: 1001 Record calls are slow under -race.
	err := db.InTx(ctx, d, func(tx *sql.Tx) error {
		for i := range 1001 {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO audit_event (at, actor, action) VALUES (?, 'a', 'x')`,
				db.Nanos(t0.Add(time.Duration(i)*time.Second))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		limit int
		want  int
		more  bool
	}{
		{0, 100, true},
		{-1, 100, true},
		{5, 5, true},
		{1000, 1000, true},
		{5000, 1000, true},
	}
	for _, tt := range tests {
		page, err := s.List(ctx, audit.Query{Limit: tt.limit})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Events) != tt.want || (page.NextCursor != "") != tt.more {
			t.Errorf("Limit %d: got %d events and cursor %q, want %d and more=%v",
				tt.limit, len(page.Events), page.NextCursor, tt.want, tt.more)
		}
	}
}

func TestAuditStoreListSubject(t *testing.T) {
	ctx := context.Background()
	s := auditTestStore(t)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	events := []audit.Event{
		{At: t0, Actor: "bob", Action: audit.KeyIssue, Subject: "bob"},
		{At: t0.Add(time.Minute), Actor: "alice", Action: audit.InviteCreate, Subject: "bob"},
		{At: t0.Add(2 * time.Minute), Actor: "bob", Action: audit.KeyIssue, Subject: "carol"},
		{At: t0.Add(3 * time.Minute), Actor: "bob", Action: audit.ArtifactCreate, Slug: "demo"},
	}
	for _, e := range events {
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.List(ctx, audit.Query{Subject: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	want := []audit.Event{events[1], events[0]}
	if diff := cmp.Diff(want, page.Events, cmpopts.IgnoreFields(audit.Event{}, "ID")); diff != "" {
		t.Errorf("List by subject (-want +got):\n%s", diff)
	}
}

func TestAuditStorePrune(t *testing.T) {
	ctx := t.Context()
	d := openAuditDB(t)
	s := audit.NewLog(d)
	cut := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	// More old events than one statement removes, then one at the cut and one after it.
	const old = 2*audit.PruneBatch + 1
	if _, err := d.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?1)
		INSERT INTO audit_event (at, actor, action, slug, subject, details)
		SELECT ?2 - i, 'alice', 'artifact.update', 'demo', '', '{}' FROM n`, old, db.Nanos(cut)); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{cut, cut.Add(time.Hour)} {
		if err := s.Record(ctx, audit.Event{At: at, Actor: "bob", Action: audit.ArtifactCreate, Slug: "kept"}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.Prune(ctx, cut)
	if err != nil {
		t.Fatal(err)
	}
	if n != old {
		t.Errorf("Prune = %d, want %d", n, old)
	}
	page, err := s.List(ctx, audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var got []time.Time
	for _, e := range page.Events {
		got = append(got, e.At)
	}
	if diff := cmp.Diff([]time.Time{cut.Add(time.Hour), cut}, got); diff != "" {
		t.Errorf("events left (-want +got):\n%s", diff)
	}
	if n, err := s.Prune(ctx, cut); err != nil || n != 0 {
		t.Errorf("a second Prune = %d, %v; want 0", n, err)
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name      string
		retention time.Duration
		wantErr   string
	}{
		{"the default", audit.DefaultRetention, ""},
		{"every event kept", 0, ""},
		{"a day", 24 * time.Hour, ""},
		{"under a day", 23 * time.Hour, "audit.retention: must be 0, to keep every event, or at least 24h"},
		{"negative", -time.Hour, "audit.retention: must be 0, to keep every event, or at least 24h"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := audit.Config{Retention: units.Duration(tt.retention)}.Validate()
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tt.wantErr {
				t.Errorf("Validate with retention %s = %q, want %q", tt.retention, got, tt.wantErr)
			}
		})
	}
}
