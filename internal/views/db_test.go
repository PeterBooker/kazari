package views_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/views"
)

var viewDay0 = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func day(n int) time.Time { return viewDay0.AddDate(0, 0, n) }

func (fx *fixture) add(t *testing.T, b views.Batch) {
	t.Helper()
	if err := fx.store.AddViews(t.Context(), b); err != nil {
		t.Fatalf("AddViews: %v", err)
	}
}

func totals(n, visitors, member, link int64) views.Totals {
	return views.Totals{Views: n, Visitors: visitors, MemberViews: member, LinkViews: link}
}

func TestStoreAddsUp(t *testing.T) {
	fx := newFixture(t, "demo", "other")
	ctx := t.Context()
	demo, other := fx.ids["demo"], fx.ids["other"]
	fx.add(t, views.Batch{
		Days: []views.DayCount{
			{ArtifactID: demo, Day: day(0), Views: 3, MemberViews: 1, LinkViews: 1},
			{ArtifactID: demo, Day: day(1), Views: 1},
			{ArtifactID: other, Day: day(1), Views: 5},
		},
		Visitors: []views.VisitorCount{
			{ArtifactID: demo, Day: day(0), Visitors: 2},
			{ArtifactID: demo, Day: day(1), Visitors: 1},
			{ArtifactID: other, Day: day(1), Visitors: 5},
		},
		Paths: []views.PathCount{
			{ArtifactID: demo, Day: day(0), Path: "index.html", Views: 2},
			{ArtifactID: demo, Day: day(0), Path: "about.html", Views: 1},
			{ArtifactID: demo, Day: day(1), Path: "index.html", Views: 1},
		},
		Readers: []views.ReaderCount{
			{ArtifactID: demo, Handle: "bob", FirstAt: day(0).Add(time.Hour), LastAt: day(0).Add(2 * time.Hour), Views: 1},
			{ArtifactID: demo, Handle: "nobody", FirstAt: day(0), LastAt: day(0), Views: 1},
		},
	})
	fx.add(t, views.Batch{
		Days: []views.DayCount{{ArtifactID: demo, Day: day(0), Views: 1, MemberViews: 1}},
		// A day's visitors are its count so far: a higher one replaces the stored, a lower one does not.
		Visitors: []views.VisitorCount{{ArtifactID: demo, Day: day(0), Visitors: 3}, {ArtifactID: demo, Day: day(1), Visitors: 0}},
		Paths:    []views.PathCount{{ArtifactID: demo, Day: day(0), Path: "about.html", Views: 2}},
		Readers: []views.ReaderCount{
			{ArtifactID: demo, Handle: "bob", FirstAt: day(1), LastAt: day(1).Add(time.Hour), Views: 2},
		},
	})

	gotDays, err := fx.store.ArtifactDays(ctx, "demo", day(0), day(2))
	if err != nil {
		t.Fatal(err)
	}
	wantDays := []views.DayTotals{{Day: day(0), Totals: totals(4, 3, 2, 1)}, {Day: day(1), Totals: totals(1, 1, 0, 0)}}
	if diff := cmp.Diff(wantDays, gotDays); diff != "" {
		t.Errorf("ArtifactDays(demo) (-want +got):\n%s", diff)
	}

	gotInstance, err := fx.store.SummaryDays(ctx, views.Every(), day(1), day(2))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]views.DayTotals{{Day: day(1), Totals: totals(6, 6, 0, 0)}}, gotInstance); diff != "" {
		t.Errorf("SummaryDays(every page, day 1) (-want +got):\n%s", diff)
	}

	gotTop, err := fx.store.TopArtifacts(ctx, views.Every(), day(0), day(2), 10)
	if err != nil {
		t.Fatal(err)
	}
	wantTop := []views.ArtifactTotals{{Slug: "demo", Totals: totals(5, 4, 2, 1)}, {Slug: "other", Totals: totals(5, 5, 0, 0)}}
	if diff := cmp.Diff(wantTop, gotTop); diff != "" {
		t.Errorf("TopArtifacts (-want +got):\n%s", diff)
	}

	gotSums, err := fx.store.ArtifactSums(ctx, []string{"demo", "missing"}, day(1), day(2))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]views.Totals{"demo": totals(1, 1, 0, 0)}, gotSums); diff != "" {
		t.Errorf("ArtifactSums (-want +got):\n%s", diff)
	}

	gotPaths, err := fx.store.TopPaths(ctx, "demo", day(0), day(2), 10)
	if err != nil {
		t.Fatal(err)
	}
	wantPaths := []views.FileViews{{Path: "about.html", Views: 3}, {Path: "index.html", Views: 3}}
	if diff := cmp.Diff(wantPaths, gotPaths); diff != "" {
		t.Errorf("TopPaths(demo) (-want +got):\n%s", diff)
	}

	gotReaders, err := fx.store.Readers(ctx, "demo", day(0), day(2), 10)
	if err != nil {
		t.Fatal(err)
	}
	wantReaders := []views.Reader{{Handle: "bob", Name: "Name of bob", FirstAt: day(0).Add(time.Hour), LastAt: day(1).Add(time.Hour), Views: 3}}
	if diff := cmp.Diff(wantReaders, gotReaders); diff != "" {
		t.Errorf("Readers(demo) (-want +got):\n%s", diff)
	}
	for _, r := range [][2]time.Time{{day(0), day(1)}, {day(2), day(3)}} {
		if got, err := fx.store.Readers(ctx, "demo", r[0], r[1], 10); err != nil || len(got) != 0 {
			t.Errorf("Readers(demo, %v, %v) = %+v, %v; want none: bob was last seen on day 1", r[0], r[1], got, err)
		}
	}
}

// The pages are ordered by their views in the range, a tie by slug, within the filter and the limit.
func TestStoreTopArtifacts(t *testing.T) {
	fx := newFixture(t, "alpha", "beta", "bobs", "docs-a", "docs-b", "gone", "quiet")
	ctx := t.Context()
	if _, err := fx.db.ExecContext(ctx, `UPDATE artifact SET owner_id = (SELECT id FROM user WHERE handle = 'bob') WHERE slug = 'bobs'`); err != nil {
		t.Fatal(err)
	}
	fx.add(t, views.Batch{
		Days: []views.DayCount{
			{ArtifactID: fx.ids["alpha"], Day: day(0), Views: 3, MemberViews: 1},
			{ArtifactID: fx.ids["alpha"], Day: day(1), Views: 2, LinkViews: 2},
			{ArtifactID: fx.ids["beta"], Day: day(0), Views: 5},
			{ArtifactID: fx.ids["bobs"], Day: day(0), Views: 7, MemberViews: 7},
			{ArtifactID: fx.ids["docs-a"], Day: day(1), Views: 2},
			{ArtifactID: fx.ids["docs-a"], Day: day(2), Views: 100},
			{ArtifactID: fx.ids["docs-b"], Day: day(1), Views: 5},
			{ArtifactID: fx.ids["gone"], Day: day(0), Views: 9},
		},
		Visitors: []views.VisitorCount{
			{ArtifactID: fx.ids["alpha"], Day: day(0), Visitors: 2},
			{ArtifactID: fx.ids["alpha"], Day: day(1), Visitors: 1},
			{ArtifactID: fx.ids["docs-b"], Day: day(1), Visitors: 4},
		},
	})
	// A purge deletes the page's counts with it; this one's stand for counts that were left behind.
	if _, err := fx.db.ExecContext(ctx, `UPDATE artifact SET deleted_at = 1, purged_at = 1 WHERE slug = 'gone'`); err != nil {
		t.Fatal(err)
	}
	var (
		alpha = views.ArtifactTotals{Slug: "alpha", Totals: totals(5, 3, 1, 2)}
		beta  = views.ArtifactTotals{Slug: "beta", Totals: totals(5, 0, 0, 0)}
		bobs  = views.ArtifactTotals{Slug: "bobs", Totals: totals(7, 0, 7, 0)}
		docsA = views.ArtifactTotals{Slug: "docs-a", Totals: totals(2, 0, 0, 0)}
		docsB = views.ArtifactTotals{Slug: "docs-b", Totals: totals(5, 4, 0, 0)}
	)
	tests := []struct {
		name     string
		f        views.Filter
		from, to time.Time
		limit    int
		want     []views.ArtifactTotals
	}{
		{"every page", views.Every(), day(0), day(2), 10, []views.ArtifactTotals{bobs, alpha, beta, docsB, docsA}},
		{"a limit inside a tie", views.Every(), day(0), day(2), 3, []views.ArtifactTotals{bobs, alpha, beta}},
		{"one day", views.Every(), day(1), day(2), 10, []views.ArtifactTotals{docsB, {Slug: "alpha", Totals: totals(2, 1, 0, 2)}, docsA}},
		{"a later day", views.Every(), day(2), day(3), 10, []views.ArtifactTotals{{Slug: "docs-a", Totals: totals(100, 0, 0, 0)}}},
		{"days without views", views.Every(), day(3), day(5), 10, nil},
		{"an owner's pages", views.Mine("alice"), day(0), day(2), 10, []views.ArtifactTotals{alpha, beta, docsB, docsA}},
		{"another owner's pages", views.Mine("bob"), day(0), day(2), 10, []views.ArtifactTotals{bobs}},
		{"nobody's pages", views.Mine("nobody"), day(0), day(2), 10, nil},
		{"slug patterns", views.Every("docs-*", "beta"), day(0), day(2), 10, []views.ArtifactTotals{beta, docsB, docsA}},
		{"an owner's pages within a slug pattern", views.Mine("alice", "docs-*"), day(0), day(2), 1, []views.ArtifactTotals{docsB}},
		{"another owner's pages outside the slug pattern", views.Mine("bob", "docs-*"), day(0), day(2), 10, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := fx.store.TopArtifacts(ctx, tt.f, tt.from, tt.to, tt.limit)
			if err != nil {
				t.Fatalf("TopArtifacts: %v", err)
			}
			if diff := cmp.Diff(tt.want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("TopArtifacts(%+v, day %d to %d, %d) (-want +got):\n%s", tt.f,
					int(tt.from.Sub(viewDay0).Hours()/24), int(tt.to.Sub(viewDay0).Hours()/24), tt.limit, diff)
			}
		})
	}
}

// The top pages are read from the pages the filter leaves to their days in the range, as the
// table is ordered, and never from every page's row of every day in the range.
func TestTopArtifactsPlan(t *testing.T) {
	fx := newFixture(t)
	const days = "SEARCH d USING PRIMARY KEY (artifact_id=? AND day>? AND day<?)"
	tests := []struct {
		name string
		f    views.Filter
	}{
		{"every page", views.Every()},
		{"an owner's pages", views.Mine("alice")},
		{"slug patterns", views.Every("docs-*", "beta")},
		{"an owner's pages within a slug pattern", views.Mine("alice", "docs-*")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query, args := views.TopArtifactsQuery(tt.f, day(0), day(30), 10)
			plan := queryPlan(t, fx.db, query, args...)
			if !strings.Contains(plan, days) || strings.Contains(plan, "view_day_day") {
				t.Errorf("plan of TopArtifacts(%+v) =\n%s\nwant %s under the artifacts, and no read of view_day_day", tt.f, plan, days)
			}
		})
	}
	query, args := views.TopArtifactsQuery(views.Every(), day(0), day(30), 10)
	if plan := queryPlan(t, fx.db, query, args...); strings.Contains(plan, "TEMP B-TREE FOR GROUP BY") {
		t.Errorf("plan of TopArtifacts(every page) =\n%s\nwant the pages added up in the order they are read, without a sort", plan)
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

func TestStoreUnknownSlug(t *testing.T) {
	fx := newFixture(t)
	ctx := t.Context()
	_, err := fx.store.ArtifactDays(ctx, "missing", day(0), day(1))
	wantNotFound(t, "ArtifactDays", err)
	_, err = fx.store.TopPaths(ctx, "missing", day(0), day(1), 10)
	wantNotFound(t, "TopPaths", err)
	_, err = fx.store.Readers(ctx, "missing", day(0), day(1), 10)
	wantNotFound(t, "Readers", err)
}

func wantNotFound(t *testing.T, name string, err error) {
	t.Helper()
	if !errors.Is(err, artifact.ErrNotFound) {
		t.Errorf("%s(missing) = %v, want artifact.ErrNotFound", name, err)
	}
}

func TestStorePrune(t *testing.T) {
	fx := newFixture(t, "demo")
	ctx := t.Context()
	id := fx.ids["demo"]
	fx.add(t, views.Batch{
		Days:  []views.DayCount{{ArtifactID: id, Day: day(0), Views: 1}, {ArtifactID: id, Day: day(1), Views: 2}},
		Paths: []views.PathCount{{ArtifactID: id, Day: day(0), Path: "index.html", Views: 1}},
		Readers: []views.ReaderCount{
			{ArtifactID: id, Handle: "bob", FirstAt: day(0), LastAt: day(0), Views: 1},
			{ArtifactID: id, Handle: "alice", FirstAt: day(0), LastAt: day(1), Views: 2},
		},
	})
	n, err := fx.store.PruneViews(ctx, day(1))
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Errorf("PruneViews(day 1) = %d rows, want 4: a day, its total, a file and a reader", n)
	}
	got, err := fx.store.ArtifactDays(ctx, "demo", day(0), day(2))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]views.DayTotals{{Day: day(1), Totals: totals(2, 0, 0, 0)}}, got); diff != "" {
		t.Errorf("ArtifactDays after prune (-want +got):\n%s", diff)
	}
	readers, err := fx.store.Readers(ctx, "demo", day(0), day(2), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(readers) != 1 || readers[0].Handle != "alice" {
		t.Errorf("Readers after prune = %+v, want alice alone: bob was last seen before the cutoff", readers)
	}
}

// A purged artifact keeps no counts, and a flush that was on its way when
// it was purged adds none.
func TestStorePurge(t *testing.T) {
	fx := newFixture(t, "demo")
	ctx := t.Context()
	id := fx.ids["demo"]
	fx.shareLink(t, "demo", "aaaaaaaa", "Acme")
	b := views.Batch{
		Days:      []views.DayCount{{ArtifactID: id, Day: day(0), Views: 1}},
		Paths:     []views.PathCount{{ArtifactID: id, Day: day(0), Path: "index.html", Views: 1}},
		Readers:   []views.ReaderCount{{ArtifactID: id, Handle: "bob", FirstAt: day(0), LastAt: day(0), Views: 1}},
		Links:     []views.LinkCount{{ArtifactID: id, Day: day(0), Link: "aaaaaaaa", Views: 1}},
		Versions:  []views.VersionCount{{ArtifactID: id, Day: day(0), Version: 1, Views: 1}},
		Referrers: []views.ReferrerCount{{ArtifactID: id, Day: day(0), Host: "example.org", Views: 1}},
		Visitors: []views.VisitorCount{
			{ArtifactID: id, Day: day(0), Visitors: 1, Seed: 7, Sketch: []byte{1}},
			{ArtifactID: id, Day: day(0), Link: "aaaaaaaa", Visitors: 1, Seed: 7, Sketch: []byte{1}},
		},
	}
	fx.add(t, b)
	tables := fx.artifactViewTables(t)
	for _, table := range tables {
		if n := fx.count(t, table); n != 1 {
			t.Fatalf("%s has %d rows before the purge, want 1: the batch must fill every table", table, n)
		}
	}
	arts, err := artifact.New(fx.db, nil, artifact.NoQuotas{}, nil, artifact.Options{Now: func() time.Time { return day(1) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := arts.Delete(ctx, artifact.Actor{Handle: "alice"}, "demo", true); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	fx.add(t, b)
	for _, table := range tables {
		if n := fx.count(t, table); n != 0 {
			t.Errorf("%s has %d rows after purge, want 0", table, n)
		}
	}
	got, err := fx.store.SummaryDays(ctx, views.Every(), day(0), day(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Views != 0 {
		t.Errorf("SummaryDays after purge = %+v, want day 0 without views", got)
	}
}

// artifactViewTables are the tables of counts that name an artifact, read from the schema.
func (fx *fixture) artifactViewTables(t *testing.T) []string {
	t.Helper()
	rows, err := fx.db.QueryContext(t.Context(),
		`SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) c ON c.name = 'artifact_id'
		 WHERE m.type = 'table' AND m.name GLOB 'view_*' AND m.name != 'view_session' ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables
}

func (fx *fixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := fx.db.QueryRowContext(t.Context(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The instance's totals are every page's days added up, through adds, a purge and a prune of several days.
func TestStoreTotalsFollowDays(t *testing.T) {
	fx := newFixture(t, "demo", "other")
	ctx := t.Context()
	demo, other := fx.ids["demo"], fx.ids["other"]
	check := func(when string) {
		t.Helper()
		got, err := fx.store.SummaryDays(ctx, views.Every(), day(0), day(4))
		if err != nil {
			t.Fatal(err)
		}
		// A slug pattern that matches every page sums the pages' rows instead.
		want, err := fx.store.SummaryDays(ctx, views.Every("*"), day(0), day(4))
		if err != nil {
			t.Fatal(err)
		}
		got = slices.DeleteFunc(got, func(d views.DayTotals) bool { return d.Totals == views.Totals{} })
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("SummaryDays of the totals %s (-pages added up +totals):\n%s", when, diff)
		}
	}
	for d := range 4 {
		fx.add(t, views.Batch{
			Days: []views.DayCount{
				{ArtifactID: demo, Day: day(d), Views: 3, MemberViews: 1, LinkViews: 1},
				{ArtifactID: other, Day: day(d), Views: 5},
			},
			Visitors: []views.VisitorCount{{ArtifactID: demo, Day: day(d), Visitors: 2}, {ArtifactID: other, Day: day(d), Visitors: 4}},
		})
	}
	fx.add(t, views.Batch{
		Days:     []views.DayCount{{ArtifactID: demo, Day: day(3), Views: 2, LinkViews: 2}},
		Visitors: []views.VisitorCount{{ArtifactID: demo, Day: day(3), Visitors: 3}},
	})
	check("after adding")

	arts, err := artifact.New(fx.db, nil, artifact.NoQuotas{}, nil, artifact.Options{Now: func() time.Time { return day(4) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := arts.Delete(ctx, artifact.Actor{Handle: "alice"}, "other", true); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	check("after a purge")

	if _, err := fx.store.PruneViews(ctx, day(3)); err != nil {
		t.Fatal(err)
	}
	check("after a prune")
	if n := fx.count(t, "view_day"); n != 1 {
		t.Errorf("view_day has %d rows after pruning three days, want day 3's alone", n)
	}
	if n := fx.count(t, "view_total_day"); n != 1 {
		t.Errorf("view_total_day has %d rows after pruning three days, want day 3's alone", n)
	}
}

// A link is stored under its ID, found by its prefix; one that no longer resolves is skipped.
func TestStoreLinkPrefix(t *testing.T) {
	fx := newFixture(t, "demo")
	fx.shareLink(t, "demo", "aaaaaaaa", "Acme")
	id := fx.ids["demo"]
	fx.add(t, views.Batch{Links: []views.LinkCount{
		{ArtifactID: id, Day: day(0), Link: "aaaaaaaa", Views: 2},
		{ArtifactID: id, Day: day(0), Link: "revoked1", Views: 5},
	}, Visitors: []views.VisitorCount{
		{ArtifactID: id, Day: day(0), Link: "aaaaaaaa", Visitors: 1, Seed: 7, Sketch: []byte{1}},
		{ArtifactID: id, Day: day(0), Link: "revoked1", Visitors: 5, Seed: 7, Sketch: []byte{1}},
	}})
	var linkID, stored int64
	if err := fx.db.QueryRowContext(t.Context(), `SELECT id FROM share_link WHERE prefix = 'aaaaaaaa'`).Scan(&linkID); err != nil {
		t.Fatal(err)
	}
	if err := fx.db.QueryRowContext(t.Context(), `SELECT sum(views) FROM view_link_day WHERE share_link_id = ?`, linkID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := fx.db.QueryRowContext(t.Context(), `SELECT count(*) FROM view_link_day`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if stored != 2 || rows != 1 {
		t.Errorf("view_link_day = %d rows, %d views under the link's ID; want 1 row of 2", rows, stored)
	}
}

func TestStorePrunesEveryTable(t *testing.T) {
	fx := newFixture(t, "demo")
	fx.shareLink(t, "demo", "aaaaaaaa", "Acme")
	id := fx.ids["demo"]
	for _, r := range []struct {
		d      time.Time
		reader string
	}{{day(0), "bob"}, {day(1), "alice"}} {
		d := r.d
		fx.add(t, views.Batch{
			Days:    []views.DayCount{{ArtifactID: id, Day: d, Views: 1}},
			Paths:   []views.PathCount{{ArtifactID: id, Day: d, Path: "index.html", Views: 1}},
			Readers: []views.ReaderCount{{ArtifactID: id, Handle: r.reader, FirstAt: d, LastAt: d, Views: 1}},
			Visitors: []views.VisitorCount{
				{Day: d, Visitors: 1, Seed: 7, Sketch: []byte{1}},
				{ArtifactID: id, Day: d, Visitors: 1, Seed: 7, Sketch: []byte{1}},
				{ArtifactID: id, Day: d, Link: "aaaaaaaa", Visitors: 1, Seed: 7, Sketch: []byte{1}},
			},
			Links:     []views.LinkCount{{ArtifactID: id, Day: d, Link: "aaaaaaaa", Views: 1}},
			Versions:  []views.VersionCount{{ArtifactID: id, Day: d, Version: 1, Views: 1}},
			Referrers: []views.ReferrerCount{{ArtifactID: id, Day: d, Host: "example.org", Views: 1}},
		})
	}
	n, err := fx.store.PruneViews(t.Context(), day(1))
	if err != nil {
		t.Fatal(err)
	}
	tables := []string{"view_day", "view_path_day", "view_reader", "view_instance_day", "view_link_day", "view_version_day", "view_referrer_day",
		"view_sketch_day", "view_link_sketch_day", "view_total_day"}
	if n != int64(len(tables)) {
		t.Errorf("PruneViews(day 1) = %d rows, want %d: one from each table", n, len(tables))
	}
	for _, table := range tables {
		var left int
		if err := fx.db.QueryRowContext(t.Context(), `SELECT count(*) FROM `+table).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left != 1 {
			t.Errorf("%s has %d rows after the prune, want day 1's alone", table, left)
		}
	}
}
