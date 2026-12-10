package views_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/views"
)

func TestServiceRange(t *testing.T) {
	fx := newFixture(t)
	svc := fx.service(views.Config{Retention: units.Duration(30 * 24 * time.Hour)})
	from, to, err := svc.Range(7)
	if err != nil {
		t.Fatalf("Range(7): %v", err)
	}
	today := views.Day(start, time.UTC)
	if !from.Equal(today.AddDate(0, 0, -6)) || !to.Equal(today.AddDate(0, 0, 1)) {
		t.Errorf("Range(7) = [%v, %v), want the six days before today and today", from, to)
	}
	for _, days := range []int{0, -1, 31} {
		if _, _, err := svc.Range(days); !errors.Is(err, artifact.ErrInvalidArgument) {
			t.Errorf("Range(%d) = %v, want ErrInvalidArgument", days, err)
		}
	}
	if got := svc.MaxRange(); got != 30 {
		t.Errorf("MaxRange() = %d, want 30", got)
	}
}

func TestServiceSummary(t *testing.T) {
	fx := newFixture(t, "demo", "other")
	rec := fx.recorder(views.RecorderOptions{})
	public := gate.Access{Via: gate.ViaPublic}
	rec.Record(pageRequest(), fx.hit("other", "index.html", public, "192.0.2.1"))
	fx.clock.Add(24 * time.Hour)
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.2"))
	flush(t, rec)

	got, err := fx.svc.Summary(t.Context(), admin, views.ScopeInstance, 3)
	if err != nil {
		t.Fatalf("Summary(3): %v", err)
	}
	day := views.Day(start, time.UTC)
	want := &views.Summary{
		Scope: views.ScopeInstance, From: day.AddDate(0, 0, -1), To: day.AddDate(0, 0, 2),
		Days: []views.DayTotals{
			{Day: day.AddDate(0, 0, -1)},
			{Day: day, Views: 1, Visitors: 1, InstanceVisitors: new(int64(1))},
			{Day: day.AddDate(0, 0, 1), Views: 2, Visitors: 2, InstanceVisitors: new(int64(2))},
		},
		Totals:           views.Totals{Views: 3, Visitors: 3},
		InstanceVisitors: new(int64(3)),
		Previous:         &views.Totals{},
		Top: []views.ArtifactTotals{
			{Slug: "demo", Views: 2, Visitors: 2},
			{Slug: "other", Views: 1, Visitors: 1},
		},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Summary(3) (-want +got):\n%s", diff)
	}
}

func TestServiceReportUnknownSlug(t *testing.T) {
	fx := newFixture(t)
	if _, err := fx.svc.Report(t.Context(), admin, "missing", 7); !errors.Is(err, artifact.ErrNotFound) {
		t.Errorf("Report(missing) = %v, want ErrNotFound", err)
	}
}

func TestServicePrune(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1"))
	flush(t, rec)
	svc := fx.service(views.Config{Retention: units.Duration(2 * 24 * time.Hour)})

	fx.clock.Add(2 * 24 * time.Hour)
	if n, err := svc.Prune(t.Context()); err != nil || n != 0 {
		t.Errorf("Prune on the last day of retention = %d, %v; want 0 rows", n, err)
	}
	fx.clock.Add(24 * time.Hour)
	if n, err := svc.Prune(t.Context()); err != nil || n != 5 {
		t.Errorf("Prune past retention = %d, %v; want 5 rows: a day, its total, a file, the page's sketch and the instance's visitors", n, err)
	}
}

func TestServiceDefaultRange(t *testing.T) {
	fx := newFixture(t)
	for _, tt := range []struct {
		name      string
		retention time.Duration
		want      int
	}{
		{"default retention", 0, views.DefaultDays},
		{"a week", 7 * 24 * time.Hour, 7},
		{"a day and a half", 36 * time.Hour, 1},
	} {
		svc := fx.service(views.Config{Retention: units.Duration(tt.retention)})
		if got := svc.DefaultRange(); got != tt.want {
			t.Errorf("%s: DefaultRange() = %d, want %d", tt.name, got, tt.want)
		}
		if _, err := svc.Summary(t.Context(), admin, views.ScopeInstance, svc.DefaultRange()); err != nil {
			t.Errorf("%s: Summary(DefaultRange()) = %v", tt.name, err)
		}
	}
}

// A page's views are its owner's and the admins'; who opened it, the admins' alone.
func TestServiceReportAccess(t *testing.T) {
	fx := newFixture(t, "demo", "binned", "mine-demo")
	if _, err := fx.db.ExecContext(t.Context(), `UPDATE artifact SET deleted_at = 1 WHERE slug = 'binned'`); err != nil {
		t.Fatal(err)
	}
	rec := fx.recorder(views.RecorderOptions{Readers: true})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaMember, Handle: "bob"}, "192.0.2.1"))
	flush(t, rec)

	alice := artifact.Actor{Handle: "alice"}
	tests := []struct {
		name        string
		svc         *views.Service
		actor       artifact.Actor
		slug        string
		want        error
		wantReaders bool
	}{
		{"owner", fx.svc, alice, "demo", nil, false},
		{"admin", fx.svc, admin, "demo", nil, true},
		{"admin with readers off", fx.service(views.Config{}), admin, "demo", nil, false},
		{"another member, who may edit it", fx.svc, artifact.Actor{Handle: "bob"}, "demo", artifact.ErrForbidden, false},
		{"another member, a page in the bin", fx.svc, artifact.Actor{Handle: "bob"}, "binned", artifact.ErrNotFound, false},
		{"owner's key for other slugs", fx.svc, artifact.Actor{Handle: "alice", Slugs: []string{"mine-*"}}, "demo", artifact.ErrForbidden, false},
		{"owner's key for this slug", fx.svc, artifact.Actor{Handle: "alice", Slugs: []string{"mine-*"}}, "mine-demo", nil, false},
		{"admin's key for other slugs", fx.svc, artifact.Actor{Handle: "root", Admin: true, Slugs: []string{"mine-*"}}, "demo", artifact.ErrForbidden, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := tt.svc.Report(t.Context(), tt.actor, tt.slug, 1)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Report(%+v, %s) = %v, want %v", tt.actor, tt.slug, err, tt.want)
			}
			if err != nil {
				return
			}
			if got := r.Readers != nil; got != tt.wantReaders {
				t.Errorf("Report(%+v, %s).Readers = %+v, want readers %v", tt.actor, tt.slug, r.Readers, tt.wantReaders)
			}
		})
	}
}

func TestServiceSummaryScopes(t *testing.T) {
	fx := newFixture(t, "demo", "mine-a")
	if _, err := fx.db.ExecContext(t.Context(),
		`INSERT INTO artifact (slug, owner_id, visibility, created_at, updated_at)
		 VALUES ('bobs', (SELECT id FROM user WHERE handle = 'bob'), 'public', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	var bobs int64
	if err := fx.db.QueryRowContext(t.Context(), `SELECT id FROM artifact WHERE slug = 'bobs'`).Scan(&bobs); err != nil {
		t.Fatal(err)
	}
	rec := fx.recorder(views.RecorderOptions{})
	public := gate.Access{Via: gate.ViaPublic}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("mine-a", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), views.Hit{ArtifactID: bobs, Path: "index.html", Access: public, IP: "192.0.2.1", UA: firefox})
	rec.Record(pageRequest(), views.Hit{ArtifactID: bobs, Path: "index.html", Access: public, IP: "192.0.2.2", UA: firefox})
	flush(t, rec)

	tests := []struct {
		name  string
		actor artifact.Actor
		scope views.Scope
		views int64
		top   []string
		want  error
	}{
		{"mine", artifact.Actor{Handle: "alice"}, views.ScopeMine, 2, []string{"demo", "mine-a"}, nil},
		{"mine, other member", artifact.Actor{Handle: "bob"}, views.ScopeMine, 2, []string{"bobs"}, nil},
		{"mine within a key's slugs", artifact.Actor{Handle: "alice", Slugs: []string{"mine-*"}}, views.ScopeMine, 1, []string{"mine-a"}, nil},
		{"mine of an admin", admin, views.ScopeMine, 0, nil, nil},
		{"instance", admin, views.ScopeInstance, 4, []string{"bobs", "demo", "mine-a"}, nil},
		{"instance within an admin key's slugs", artifact.Actor{Handle: "root", Admin: true, Slugs: []string{"demo"}}, views.ScopeInstance, 1, []string{"demo"}, nil},
		{"instance for a member", artifact.Actor{Handle: "alice"}, views.ScopeInstance, 0, nil, artifact.ErrForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := fx.svc.Summary(t.Context(), tt.actor, tt.scope, 1)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Summary(%+v, %s) = %v, want %v", tt.actor, tt.scope, err, tt.want)
			}
			if err != nil {
				return
			}
			var top []string
			for _, a := range s.Top {
				top = append(top, a.Slug)
			}
			if s.Totals.Views != tt.views || !slices.Equal(top, tt.top) || s.Days[len(s.Days)-1].Views != tt.views {
				t.Errorf("Summary(%+v, %s) = %d views, top %v, today %d; want %d and %v", tt.actor, tt.scope,
					s.Totals.Views, top, s.Days[len(s.Days)-1].Views, tt.views, tt.top)
			}
		})
	}
}

// The period before is left out where it reaches past the retention, rather than shown as nothing.
func TestServicePrevious(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1"))
	flush(t, rec)
	fx.clock.Add(7 * 24 * time.Hour)
	svc := fx.service(views.Config{Retention: units.Duration(14 * 24 * time.Hour)})
	for _, tt := range []struct {
		days int
		want *views.Totals
	}{
		{7, &views.Totals{Views: 1, Visitors: 1}},
		{8, nil},
	} {
		r, err := svc.Report(t.Context(), admin, "demo", tt.days)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(tt.want, r.Previous); diff != "" {
			t.Errorf("Report(demo, %d).Previous with 14 days kept (-want +got):\n%s", tt.days, diff)
		}
		s, err := svc.Summary(t.Context(), admin, views.ScopeInstance, tt.days)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(tt.want, s.Previous); diff != "" {
			t.Errorf("Summary(%d).Previous with 14 days kept (-want +got):\n%s", tt.days, diff)
		}
	}
}

// views_30d is the owner's and the admins' to see.
func TestServiceCount(t *testing.T) {
	fx := newFixture(t, "demo", "other")
	rec := fx.recorder(views.RecorderOptions{})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.2"))
	flush(t, rec)
	for _, tt := range []struct {
		name string
		p    auth.Principal
		want int64
	}{
		{"owner", auth.Principal{Handle: "alice"}, 2},
		{"admin", auth.Principal{Handle: "boss", Admin: true}, 2},
		{"another member", auth.Principal{Handle: "bob"}, 0},
	} {
		items := []artifact.View{{Slug: "demo", Owner: "alice"}, {Slug: "other", Owner: "alice"}}
		if err := fx.svc.Count(t.Context(), tt.p, items); err != nil {
			t.Fatal(err)
		}
		if items[0].Views30d != tt.want || items[1].Views30d != 0 {
			t.Errorf("%s: Count = %d and %d views, want %d and 0", tt.name, items[0].Views30d, items[1].Views30d, tt.want)
		}
	}
}

// A range across a change of summer time at midnight still lists each date once.
func TestServiceRangeAcrossMidnightChange(t *testing.T) {
	fx := newFixture(t, "demo")
	fx.clock.t = time.Date(2026, 9, 10, 15, 0, 0, 0, time.UTC)
	cfg := views.Config{Timezone: "America/Santiago"}
	rec := fx.recorder(views.RecorderOptions{Config: cfg})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1"))
	flush(t, rec)
	r, err := fx.service(cfg).Report(t.Context(), admin, "demo", 14)
	if err != nil {
		t.Fatal(err)
	}
	v := r.View()
	want := time.Date(2026, 8, 28, 0, 0, 0, 0, time.UTC)
	for i, d := range v.Days {
		if d.Day != want.AddDate(0, 0, i).Format(time.DateOnly) {
			t.Fatalf("Report(demo).Days[%d] = %s, want %s: %+v", i, d.Day, want.AddDate(0, 0, i).Format(time.DateOnly), v.Days)
		}
	}
	if v.From != "2026-08-28" || v.To != "2026-09-10" || v.Totals.Views != 1 || v.Days[len(v.Days)-1].Views != 1 {
		t.Errorf("Report(demo) = %s to %s, %d views, today %d; want 2026-08-28 to 2026-09-10 and the view today", v.From, v.To, v.Totals.Views, v.Days[len(v.Days)-1].Views)
	}
}

// BenchmarkSummary is the summary of the instance over the default range, where each of 2,000
// pages has a row for each of 60 days.
func BenchmarkSummary(b *testing.B) {
	fx := newFixture(b)
	ctx := b.Context()
	const pages, days = 2000, 60
	if _, err := fx.db.ExecContext(ctx,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		 INSERT INTO artifact (slug, owner_id, visibility, created_at, updated_at)
		 SELECT printf('page-%04d', i), (SELECT id FROM user WHERE handle = 'alice'), 'public', 0, 0 FROM n`, pages); err != nil {
		b.Fatal(err)
	}
	// A day at a time, the oldest first, as the flushes wrote them.
	if _, err := fx.db.ExecContext(ctx,
		`WITH RECURSIVE n(d) AS (SELECT ? UNION ALL SELECT d - 1 FROM n WHERE d > 0)
		 INSERT INTO view_day (artifact_id, day, views, visitors, member_views, link_views)
		 SELECT a.id, ? - d * ?, 1 + (a.id * 31 + d * 7) % 97, 1 + (a.id + d) % 13, (a.id + d) % 5, (a.id + d) % 3
		 FROM n CROSS JOIN artifact a ORDER BY d DESC, a.id`,
		days-1, db.Nanos(views.Day(start, time.UTC)), int64(24*time.Hour)); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		sum, err := fx.svc.Summary(ctx, admin, views.ScopeInstance, views.DefaultDays)
		if err != nil {
			b.Fatal(err)
		}
		if len(sum.Top) != views.TopArtifacts {
			b.Fatalf("Summary(instance) has %d top pages, want %d", len(sum.Top), views.TopArtifacts)
		}
	}
}
