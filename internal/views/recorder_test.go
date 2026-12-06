package views_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/views"
)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

var start = time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fixture struct {
	db    *db.DB
	arts  *artifact.Service
	store *views.Store
	clock *clock
	svc   *views.Service
	ids   map[string]int64
}

func newFixture(t *testing.T, slugs ...string) *fixture {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, h := range []string{"alice", "bob"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO user (handle, display_name, role, created_at) VALUES (?, ?, 'member', 0)`,
			h, "Name of "+h); err != nil {
			t.Fatalf("create user %s: %v", h, err)
		}
	}
	c := &clock{t: start}
	arts, err := artifact.New(db, nil, artifact.NoQuotas{}, nil, artifact.Options{Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	fx := &fixture{db: db, arts: arts, store: views.NewStore(db), clock: c, ids: map[string]int64{}}
	fx.svc = fx.service(views.Config{Readers: true})
	for _, slug := range slugs {
		res, err := db.ExecContext(ctx,
			`INSERT INTO artifact (slug, owner_id, visibility, created_at, updated_at)
			 VALUES (?, (SELECT id FROM user WHERE handle = 'alice'), 'public', 0, 0)`, slug)
		if err != nil {
			t.Fatalf("create artifact %s: %v", slug, err)
		}
		if fx.ids[slug], err = res.LastInsertId(); err != nil {
			t.Fatal(err)
		}
	}
	return fx
}

// admin may read every page's views and readers.
var admin = artifact.Actor{Handle: "admin", Admin: true}

func (fx *fixture) service(c views.Config) *views.Service {
	return views.New(fx.db, fx.arts, views.Options{Config: c, Now: fx.clock.Now})
}

func (fx *fixture) recorder(o views.RecorderOptions) *views.Recorder {
	o.Now = fx.clock.Now
	return views.NewRecorder(fx.db, o)
}

func (fx *fixture) hit(slug, path string, a gate.Access, ip string) views.Hit {
	return views.Hit{ArtifactID: fx.ids[slug], Path: path, Access: a, IP: ip, UA: firefox}
}

func (fx *fixture) report(t *testing.T, slug string, days int) *views.Report {
	t.Helper()
	r, err := fx.svc.Report(t.Context(), admin, slug, days)
	if err != nil {
		t.Fatalf("Report(%s, %d): %v", slug, days, err)
	}
	return r
}

func flush(t *testing.T, rec *views.Recorder) {
	t.Helper()
	if err := rec.Flush(t.Context()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

func TestRecorderCounts(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{Readers: true})
	public := gate.Access{Via: gate.ViaPublic}
	bob := gate.Access{Via: gate.ViaMember, Handle: "bob"}
	link := gate.Access{Via: gate.ViaShareLink}

	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "about.html", bob, "192.0.2.2"))
	fx.clock.Add(time.Hour)
	rec.Record(pageRequest(), fx.hit("demo", "index.html", bob, "192.0.2.2"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", link, "192.0.2.3"))
	bot := pageRequest()
	bot.Header.Set("User-Agent", "Googlebot/2.1")
	rec.Record(bot, fx.hit("demo", "index.html", public, "192.0.2.4"))
	// A request let in by an API key is a tool's, in whatever browser.
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaKey, Handle: "ci"}, "192.0.2.5"))
	flush(t, rec)

	got := fx.report(t, "demo", 1)
	if want := (views.Totals{Views: 5, Visitors: 3, MemberViews: 2, LinkViews: 1}); got.Totals != want {
		t.Errorf("Report(demo).Totals = %+v, want %+v", got.Totals, want)
	}
	wantFiles := []views.FileViews{{Path: "index.html", Views: 4}, {Path: "about.html", Views: 1}}
	if diff := cmp.Diff(wantFiles, got.Files); diff != "" {
		t.Errorf("Report(demo).Files (-want +got):\n%s", diff)
	}
	wantReaders := []views.Reader{{Handle: "bob", Name: "Name of bob", FirstAt: start, LastAt: start.Add(time.Hour), Views: 2}}
	if diff := cmp.Diff(wantReaders, got.Readers); diff != "" {
		t.Errorf("Report(demo).Readers (-want +got):\n%s", diff)
	}
}

// A visitor is told apart for one day only, and nothing that identified them is stored.
func TestRecorderVisitorsPerDay(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{})
	h := fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1")
	rec.Record(pageRequest(), h)
	rec.Record(pageRequest(), h)
	fx.clock.Add(24 * time.Hour)
	rec.Record(pageRequest(), h)
	flush(t, rec)

	got := fx.report(t, "demo", 2)
	want := []views.DayTotals{
		{Day: views.Day(start, time.UTC), Views: 2, Visitors: 1},
		{Day: views.Day(start, time.UTC).AddDate(0, 0, 1), Views: 1, Visitors: 1},
	}
	if diff := cmp.Diff(want, got.Days); diff != "" {
		t.Errorf("Report(demo).Days (-want +got):\n%s", diff)
	}
}

func TestRecorderReadersOff(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{Readers: false})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaMember, Handle: "bob"}, "192.0.2.1"))
	flush(t, rec)
	got := fx.report(t, "demo", 1)
	if got.Totals.MemberViews != 1 || len(got.Readers) != 0 {
		t.Errorf("Report(demo) with readers off = %+v member views and readers %+v, want 1 and none", got.Totals.MemberViews, got.Readers)
	}
}

func TestRecorderMaxPending(t *testing.T) {
	fx := newFixture(t, "demo", "other")
	// One artifact's day and file, and the instance's day, take three keys; the other's do not fit.
	rec := fx.recorder(views.RecorderOptions{MaxPending: 3})
	public := gate.Access{Via: gate.ViaPublic}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("other", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.2"))
	flush(t, rec)
	if got := fx.report(t, "demo", 1).Totals.Views; got != 2 {
		t.Errorf("Report(demo).Totals.Views = %d, want 2", got)
	}
	if got := fx.report(t, "other", 1).Totals.Views; got != 0 {
		t.Errorf("Report(other).Totals.Views = %d, want 0: past MaxPending a new key is dropped", got)
	}
}

// failWrites makes every write of counts fail, as a full disk would.
func (fx *fixture) failWrites(t *testing.T, fail bool) {
	t.Helper()
	stmt := `DROP TRIGGER fail_views`
	if fail {
		stmt = `CREATE TRIGGER fail_views BEFORE INSERT ON view_day BEGIN SELECT RAISE(ABORT, 'disk full'); END`
	}
	if _, err := fx.db.ExecContext(t.Context(), stmt); err != nil {
		t.Fatalf("failWrites(%v): %v", fail, err)
	}
}

func TestRecorderKeepsCountsWhenFlushFails(t *testing.T) {
	fx := newFixture(t, "demo")
	fx.failWrites(t, true)
	rec := fx.recorder(views.RecorderOptions{Readers: true})
	bob := gate.Access{Via: gate.ViaMember, Handle: "bob"}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", bob, "192.0.2.1"))
	if err := rec.Flush(t.Context()); err == nil {
		t.Fatal("Flush with a failing store succeeded")
	}
	fx.clock.Add(time.Minute)
	rec.Record(pageRequest(), fx.hit("demo", "index.html", bob, "192.0.2.1"))
	fx.failWrites(t, false)
	flush(t, rec)

	got := fx.report(t, "demo", 1)
	if want := (views.Totals{Views: 2, Visitors: 1, MemberViews: 2}); got.Totals != want {
		t.Errorf("Report(demo).Totals = %+v, want %+v", got.Totals, want)
	}
	wantReaders := []views.Reader{{Handle: "bob", Name: "Name of bob", FirstAt: start, LastAt: start.Add(time.Minute), Views: 2}}
	if diff := cmp.Diff(wantReaders, got.Readers); diff != "" {
		t.Errorf("Report(demo).Readers (-want +got):\n%s", diff)
	}
}

func TestRecorderConcurrent(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{})
	h := fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				rec.Record(pageRequest(), h)
			}
		})
	}
	wg.Go(func() {
		for range 5 {
			if err := rec.Flush(context.WithoutCancel(t.Context())); err != nil {
				t.Errorf("Flush: %v", err)
			}
		}
	})
	wg.Wait()
	flush(t, rec)
	if got := fx.report(t, "demo", 1).Totals; got.Views != 400 || got.Visitors != 1 {
		t.Errorf("Report(demo).Totals = %+v, want 400 views by 1 visitor", got)
	}
}

// Counting a view that adds no key allocates nothing: it runs on every page view.
func TestRecordAllocations(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{Readers: true})
	r := pageRequest()
	h := fx.hit("demo", "index.html", gate.Access{Via: gate.ViaMember, Handle: "bob"}, "192.0.2.1")
	rec.Record(r, h)
	if n := testing.AllocsPerRun(100, func() { rec.Record(r, h) }); n != 0 {
		t.Errorf("Record allocates %v times per view, want 0", n)
	}
	bot := pageRequest()
	bot.Header.Set("User-Agent", "Googlebot/2.1")
	if n := testing.AllocsPerRun(100, func() { rec.Record(bot, h) }); n != 0 {
		t.Errorf("Record allocates %v times per bot request, want 0", n)
	}
}

func BenchmarkRecord(b *testing.B) {
	rec := views.NewRecorder(nil, views.RecorderOptions{Readers: true})
	r := pageRequest()
	h := views.Hit{ArtifactID: 1, Path: "index.html", Access: gate.Access{Via: gate.ViaPublic}, IP: "192.0.2.1", UA: firefox}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			rec.Record(r, h)
		}
	})
}

// One person on two pages is two daily visitors of the pages, and one of the instance.
func TestRecorderInstanceVisitors(t *testing.T) {
	fx := newFixture(t, "demo", "other")
	rec := fx.recorder(views.RecorderOptions{MaxVisitors: 2})
	public := gate.Access{Via: gate.ViaPublic}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("other", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.2"))
	// Past MaxVisitors the view counts, but not as a new visitor of either.
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.3"))
	flush(t, rec)

	s, err := fx.svc.Summary(t.Context(), admin, views.ScopeInstance, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Totals.Views != 4 || s.Totals.Visitors != 2 || s.InstanceVisitors == nil || *s.InstanceVisitors != 2 {
		t.Errorf("Summary(instance) = %+v with instance visitors %v, want 4 views, 2 daily visitors and 2 visitors of the instance",
			s.Totals, s.InstanceVisitors)
	}
	mine, err := fx.svc.Summary(t.Context(), artifact.Actor{Handle: "alice"}, views.ScopeMine, 1)
	if err != nil {
		t.Fatal(err)
	}
	if mine.InstanceVisitors != nil || mine.Days[0].InstanceVisitors != nil {
		t.Errorf("Summary(mine) has instance visitors %v, want none", mine.InstanceVisitors)
	}
}

func TestRecorderRestoresInstanceVisitors(t *testing.T) {
	fx := newFixture(t, "demo")
	fx.failWrites(t, true)
	rec := fx.recorder(views.RecorderOptions{})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1"))
	if err := rec.Flush(t.Context()); err == nil {
		t.Fatal("Flush with a failing store succeeded")
	}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.2"))
	fx.failWrites(t, false)
	flush(t, rec)
	s, err := fx.svc.Summary(t.Context(), admin, views.ScopeInstance, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.InstanceVisitors == nil || *s.InstanceVisitors != 2 {
		t.Errorf("instance visitors after a failed flush = %v, want 2", s.InstanceVisitors)
	}
}

// Days start at midnight in the configured zone, on a day of 25 hours too, and a
// visitor is told apart from one local midnight to the next.
func TestRecorderTimezone(t *testing.T) {
	fx := newFixture(t, "demo")
	cfg := views.Config{Timezone: "Europe/Oslo"}
	oslo := cfg.Location()
	// 23:30 in Oslo, the evening before the clocks go back.
	fx.clock.t = time.Date(2026, 10, 24, 21, 30, 0, 0, time.UTC)
	rec := fx.recorder(views.RecorderOptions{Config: cfg})
	svc := fx.service(cfg)
	h := fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1")
	rec.Record(pageRequest(), h)
	fx.clock.Add(time.Hour) // 00:30 on the 25th
	rec.Record(pageRequest(), h)
	fx.clock.Add(24 * time.Hour) // 23:30 still: the 25th has 25 hours
	rec.Record(pageRequest(), h)
	fx.clock.Add(time.Hour) // 00:30 on the 26th
	rec.Record(pageRequest(), h)
	flush(t, rec)

	r, err := svc.Report(t.Context(), admin, "demo", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []views.DayTotals{
		{Day: time.Date(2026, 10, 24, 0, 0, 0, 0, oslo), Totals: views.Totals{Views: 1, Visitors: 1}},
		{Day: time.Date(2026, 10, 25, 0, 0, 0, 0, oslo), Totals: views.Totals{Views: 2, Visitors: 1}},
		{Day: time.Date(2026, 10, 26, 0, 0, 0, 0, oslo), Totals: views.Totals{Views: 1, Visitors: 1}},
	}
	if diff := cmp.Diff(want, r.Days, cmp.Comparer(func(a, b time.Time) bool { return a.Equal(b) })); diff != "" {
		t.Errorf("Report(demo) in Europe/Oslo (-want +got):\n%s", diff)
	}
}

// Days counted in another zone add up on the day they fall on, rather than one hiding the other.
func TestServiceTimezoneChanged(t *testing.T) {
	fx := newFixture(t, "demo")
	id := fx.ids["demo"]
	utcDay := views.Day(start, time.UTC)
	fx.add(t, views.Batch{Days: []views.DayCount{
		{ArtifactID: id, Day: utcDay, Views: 2, Visitors: 2},
		{ArtifactID: id, Day: utcDay.Add(-time.Hour), Views: 3, Visitors: 1},
	}})
	r, err := fx.service(views.Config{Timezone: "Europe/Oslo"}).Report(t.Context(), admin, "demo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := (views.Totals{Views: 5, Visitors: 3}); r.Totals != want {
		t.Errorf("Report(demo) over days of two zones = %+v, want %+v", r.Totals, want)
	}
}
