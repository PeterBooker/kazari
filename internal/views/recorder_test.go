package views_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/units"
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

func newFixture(t testing.TB, slugs ...string) *fixture {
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

// Past MaxSketchBytes a view counts, but not as a new visitor where telling it apart takes more memory.
func TestRecorderSketchesFull(t *testing.T) {
	fx := newFixture(t, "demo")
	// Room for the page's sketch and the instance's, and three visitors between them.
	rec := fx.recorder(views.RecorderOptions{MaxSketchBytes: 2*views.SketchOverhead + 3*4})
	public := gate.Access{Via: gate.ViaPublic}
	for _, ip := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.1"} {
		rec.Record(pageRequest(), fx.hit("demo", "index.html", public, ip))
	}
	flush(t, rec)
	s, err := fx.svc.Summary(t.Context(), admin, views.ScopeInstance, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Totals.Views != 4 || s.Totals.Visitors != 2 || s.InstanceVisitors == nil || *s.InstanceVisitors != 1 {
		t.Errorf("Summary(instance) = %+v with instance visitors %v, want 4 views, 2 visitors of the page and 1 of the instance: all the sketches hold",
			s.Totals, s.InstanceVisitors)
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
	rec := fx.recorder(views.RecorderOptions{})
	public := gate.Access{Via: gate.ViaPublic}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("other", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.2"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.2"))
	flush(t, rec)

	s, err := fx.svc.Summary(t.Context(), admin, views.ScopeInstance, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Totals.Views != 4 || s.Totals.Visitors != 3 || s.InstanceVisitors == nil || *s.InstanceVisitors != 2 {
		t.Errorf("Summary(instance) = %+v with instance visitors %v, want 4 views, 3 daily visitors and 2 visitors of the instance",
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
		{Day: time.Date(2026, 10, 24, 0, 0, 0, 0, oslo), Views: 1, Visitors: 1},
		{Day: time.Date(2026, 10, 25, 0, 0, 0, 0, oslo), Views: 2, Visitors: 1},
		{Day: time.Date(2026, 10, 26, 0, 0, 0, 0, oslo), Views: 1, Visitors: 1},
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
		{ArtifactID: id, Day: utcDay, Views: 2},
		{ArtifactID: id, Day: utcDay.Add(-time.Hour), Views: 3},
	}, Visitors: []views.VisitorCount{
		{ArtifactID: id, Day: utcDay, Visitors: 2},
		{ArtifactID: id, Day: utcDay.Add(-time.Hour), Visitors: 1},
	}})
	r, err := fx.service(views.Config{Timezone: "Europe/Oslo"}).Report(t.Context(), admin, "demo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := (views.Totals{Views: 5, Visitors: 3}); r.Totals != want {
		t.Errorf("Report(demo) over days of two zones = %+v, want %+v", r.Totals, want)
	}
}

func (fx *fixture) shareLink(t *testing.T, slug, prefix, label string) {
	t.Helper()
	if _, err := fx.db.ExecContext(t.Context(),
		`INSERT INTO share_link (artifact_id, prefix, token_hash, label, created_at, expires_at) VALUES (?, ?, ?, ?, 0, 0)`,
		fx.ids[slug], prefix, "hash-"+prefix, label); err != nil {
		t.Fatalf("create share link %s: %v", prefix, err)
	}
}

// A link's visitors are its own: one already counted on the page through another way in still counts for it.
func TestRecorderLinksVersionsReferrers(t *testing.T) {
	fx := newFixture(t, "demo")
	fx.shareLink(t, "demo", "aaaaaaaa", "Acme")
	fx.shareLink(t, "demo", "bbbbbbbb", "Beta")
	rec := fx.recorder(views.RecorderOptions{Referrers: true, BaseDomain: "art.test"})
	acme := gate.Access{Via: gate.ViaShareLink, Link: "aaaaaaaa", LinkLabel: "Acme"}
	beta := gate.Access{Via: gate.ViaShareLink, Link: "bbbbbbbb", LinkLabel: "Beta"}
	gone := gate.Access{Via: gate.ViaShareLink, Link: "cccccccc"}
	public := gate.Access{Via: gate.ViaPublic}
	hit := func(a gate.Access, ip string, version int, referrer string) views.Hit {
		h := fx.hit("demo", "index.html", a, ip)
		h.Version, h.Referrer = version, referrer
		return h
	}
	rec.Record(pageRequest(), hit(public, "192.0.2.1", 1, "https://news.example.org/item"))
	rec.Record(pageRequest(), hit(acme, "192.0.2.1", 1, ""))
	rec.Record(pageRequest(), hit(acme, "192.0.2.1", 2, "https://www.example.org/"))
	rec.Record(pageRequest(), hit(acme, "192.0.2.2", 2, "https://demo.art.test/"))
	rec.Record(pageRequest(), hit(beta, "192.0.2.2", 2, "https://example.org/"))
	rec.Record(pageRequest(), hit(gone, "192.0.2.3", 2, ""))
	flush(t, rec)

	r := fx.report(t, "demo", 1)
	today := views.Day(start, time.UTC)
	wantLinks := []views.LinkViews{
		{Prefix: "aaaaaaaa", Label: "Acme", Views: 3, Visitors: 2, First: today, Last: today},
		{Prefix: "bbbbbbbb", Label: "Beta", Views: 1, Visitors: 1, First: today, Last: today},
	}
	if diff := cmp.Diff(wantLinks, r.Links); diff != "" {
		t.Errorf("Report(demo).Links (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]views.VersionViews{{Version: 2, Views: 4}, {Version: 1, Views: 2}}, r.Versions); diff != "" {
		t.Errorf("Report(demo).Versions (-want +got):\n%s", diff)
	}
	wantHosts := []views.ReferrerViews{{Host: "example.org", Views: 2}, {Host: "news.example.org", Views: 1}}
	if diff := cmp.Diff(wantHosts, r.Referrers); diff != "" {
		t.Errorf("Report(demo).Referrers (-want +got):\n%s", diff)
	}
}

func TestRecorderReferrersOff(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{BaseDomain: "art.test"})
	h := fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1")
	h.Referrer = "https://example.org/"
	rec.Record(pageRequest(), h)
	flush(t, rec)
	if r := fx.report(t, "demo", 1); len(r.Referrers) != 0 || r.Totals.Views != 1 {
		t.Errorf("Report(demo) with referrers off = %d views, referrers %v; want 1 and none", r.Totals.Views, r.Referrers)
	}
}

// Past MaxReferrers hosts a page's view counts, but a new host is not kept; one already kept still is.
func TestRecorderMaxReferrers(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{Referrers: true, BaseDomain: "art.test"})
	from := func(host string) views.Hit {
		h := fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1")
		h.Referrer = "https://" + host + "/"
		return h
	}
	for i := range views.MaxReferrers + 5 {
		rec.Record(pageRequest(), from(fmt.Sprintf("site%02d.example", i)))
	}
	rec.Record(pageRequest(), from("site00.example"))
	flush(t, rec)
	var hosts int
	if err := fx.db.QueryRowContext(t.Context(), `SELECT count(DISTINCT host) FROM view_referrer_day`).Scan(&hosts); err != nil {
		t.Fatal(err)
	}
	r := fx.report(t, "demo", 1)
	if hosts != views.MaxReferrers || r.Totals.Views != int64(views.MaxReferrers+6) || r.Referrers[0] != (views.ReferrerViews{Host: "site00.example", Views: 2}) {
		t.Errorf("after %d hosts: %d kept, %d views, top %+v; want %d kept, %d views and site00.example twice",
			views.MaxReferrers+5, hosts, r.Totals.Views, r.Referrers[0], views.MaxReferrers, views.MaxReferrers+6)
	}
}

func TestRecorderRestoresBreakdowns(t *testing.T) {
	fx := newFixture(t, "demo")
	fx.shareLink(t, "demo", "aaaaaaaa", "Acme")
	fx.failWrites(t, true)
	rec := fx.recorder(views.RecorderOptions{Referrers: true, BaseDomain: "art.test"})
	h := fx.hit("demo", "index.html", gate.Access{Via: gate.ViaShareLink, Link: "aaaaaaaa"}, "192.0.2.1")
	h.Version, h.Referrer = 3, "https://example.org/"
	rec.Record(pageRequest(), h)
	if err := rec.Flush(t.Context()); err == nil {
		t.Fatal("Flush with a failing store succeeded")
	}
	rec.Record(pageRequest(), h)
	fx.failWrites(t, false)
	flush(t, rec)
	r := fx.report(t, "demo", 1)
	if len(r.Links) != 1 || r.Links[0].Views != 2 || r.Links[0].Visitors != 1 ||
		len(r.Versions) != 1 || r.Versions[0].Views != 2 || len(r.Referrers) != 1 || r.Referrers[0].Views != 2 {
		t.Errorf("Report(demo) after a failed flush = links %+v, versions %+v, referrers %+v; want 2 views each, 1 link visitor",
			r.Links, r.Versions, r.Referrers)
	}
}

// A view whose clock reads the day before, as one that raced midnight does, counts on the new day and
// keeps its visitors told apart.
func TestRecorderDayOnlyMovesForward(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{})
	h := fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1")
	fx.clock.Add(24 * time.Hour)
	rec.Record(pageRequest(), h)
	fx.clock.Add(-24 * time.Hour)
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.2"))
	fx.clock.Add(24 * time.Hour)
	rec.Record(pageRequest(), h)
	flush(t, rec)
	if got := fx.report(t, "demo", 2); got.Totals != (views.Totals{Views: 3, Visitors: 2}) || got.Days[0].Views != 0 {
		t.Errorf("Report(demo) = %+v over %+v; want 3 views by 2 visitors, all on the new day", got.Totals, got.Days)
	}
}

func (fx *fixture) load(t *testing.T, rec *views.Recorder) {
	t.Helper()
	if err := rec.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

// A restart carries on the day's count: a visitor of before it is not a new one after.
func TestRecorderLoad(t *testing.T) {
	fx := newFixture(t, "demo")
	fx.shareLink(t, "demo", "aaaaaaaa", "Acme")
	public, link := gate.Access{Via: gate.ViaPublic}, gate.Access{Via: gate.ViaShareLink, Link: "aaaaaaaa"}
	rec := fx.recorder(views.RecorderOptions{})
	fx.load(t, rec)
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", link, "192.0.2.2"))
	flush(t, rec)

	rec = fx.recorder(views.RecorderOptions{})
	fx.load(t, rec)
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", link, "192.0.2.2"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", link, "192.0.2.3"))
	flush(t, rec)

	r := fx.report(t, "demo", 1)
	if r.Totals.Views != 5 || r.Totals.Visitors != 3 {
		t.Errorf("Report.Totals after a restart = %+v, want 5 views of 3 visitors", r.Totals)
	}
	if len(r.Links) != 1 || r.Links[0].Views != 3 || r.Links[0].Visitors != 2 {
		t.Errorf("Report.Links after a restart = %+v, want 3 views of 2 visitors through the link", r.Links)
	}
	s, err := fx.svc.Summary(t.Context(), admin, views.ScopeInstance, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.InstanceVisitors == nil || *s.InstanceVisitors != 3 {
		t.Errorf("Summary.InstanceVisitors after a restart = %v, want 3", s.InstanceVisitors)
	}
}

// seeds is the stored seeds' IDs; sketches the days that have a page's sketch.
func (fx *fixture) seeds(t *testing.T) (seeds []int64, sketches int) {
	t.Helper()
	rows, err := fx.db.QueryContext(t.Context(), `SELECT id FROM view_seed ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		seeds = append(seeds, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var instance int
	if err := fx.db.QueryRowContext(t.Context(), `SELECT count(*) FROM view_instance_day WHERE sketch IS NOT NULL`).Scan(&instance); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := fx.db.QueryRowContext(t.Context(), `SELECT count(DISTINCT day) FROM view_sketch_day`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != instance {
		t.Errorf("view_sketch_day has %d days, view_instance_day %d with a sketch; want as many", n, instance)
	}
	return seeds, instance
}

// With a window of a day, the day's end takes the seed and the sketches with it, views or none: what is
// left of a visitor is a count.
func TestRecorderDayWindow(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{})
	public := gate.Access{Via: gate.ViaPublic}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	flush(t, rec)
	first, sketches := fx.seeds(t)
	if len(first) != 1 || sketches != 1 {
		t.Fatalf("after a day's flush: seeds %v and %d days of sketches, want one of each", first, sketches)
	}

	fx.clock.Add(24 * time.Hour)
	flush(t, rec)
	second, sketches := fx.seeds(t)
	if len(second) != 1 || second[0] == first[0] || sketches != 0 {
		t.Errorf("after the flush of the day after: seeds %v (were %v) and %d days of sketches, want a new seed alone", second, first, sketches)
	}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	flush(t, rec)
	r := fx.report(t, "demo", 2)
	if r.Totals.Visitors != 2 || r.UniqueVisitors != nil {
		t.Errorf("Report over two days = %d visitors, unique %v; want 2 daily visitors and no count across days", r.Totals.Visitors, r.UniqueVisitors)
	}
}

// With a window of a month a visitor of several days is one of the month, and one more of the next.
func TestRecorderMonthWindow(t *testing.T) {
	fx := newFixture(t, "demo", "other")
	cfg := views.Config{VisitorWindow: views.WindowMonth, Timezone: "UTC", Retention: units.Duration(366 * 24 * time.Hour)}
	rec := fx.recorder(views.RecorderOptions{Config: cfg})
	svc := fx.service(cfg)
	public := gate.Access{Via: gate.ViaPublic}
	// 22, 23 and 24 November, then 2 December.
	for i, wait := range []time.Duration{0, 24 * time.Hour, 24 * time.Hour, 8 * 24 * time.Hour} {
		fx.clock.Add(wait)
		if i == 2 {
			// A restart within the month keeps its seed.
			flush(t, rec)
			rec = fx.recorder(views.RecorderOptions{Config: cfg})
			fx.load(t, rec)
		}
		rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
		rec.Record(pageRequest(), fx.hit("other", "index.html", public, "192.0.2.1"))
		if i == 1 {
			rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.2"))
		}
	}
	flush(t, rec)

	if seeds, sketches := fx.seeds(t); len(seeds) != 1 || sketches != 4 {
		t.Errorf("seeds %v and %d days of sketches, want December's seed alone and every day's sketch", seeds, sketches)
	}
	r, err := svc.Report(t.Context(), admin, "demo", 30)
	if err != nil {
		t.Fatal(err)
	}
	if r.Totals.Visitors != 5 || r.UniqueVisitors == nil || *r.UniqueVisitors != 3 {
		t.Errorf("Report(demo) = %d daily visitors, unique %v; want 5, and 3 unique: two in November, one of them again in December",
			r.Totals.Visitors, r.UniqueVisitors)
	}
	s, err := svc.Summary(t.Context(), admin, views.ScopeInstance, 30)
	if err != nil {
		t.Fatal(err)
	}
	if s.UniqueVisitors == nil || *s.UniqueVisitors != 3 {
		t.Errorf("Summary(instance).UniqueVisitors = %v, want 3: one person on two pages is one", s.UniqueVisitors)
	}
	mine, err := svc.Summary(t.Context(), artifact.Actor{Handle: "alice"}, views.ScopeMine, 30)
	if err != nil {
		t.Fatal(err)
	}
	if mine.UniqueVisitors != nil {
		t.Errorf("Summary(mine).UniqueVisitors = %v, want none", *mine.UniqueVisitors)
	}
}

// A flush that fails writes the day's visitors with the next, a day late or not.
func TestRecorderFlushFailsKeepsVisitors(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{})
	public := gate.Access{Via: gate.ViaPublic}
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.2"))
	fx.failWrites(t, true)
	if err := rec.Flush(t.Context()); err == nil {
		t.Fatal("Flush with failing writes = nil, want an error")
	}
	fx.clock.Add(24 * time.Hour)
	if err := rec.Flush(t.Context()); err == nil {
		t.Fatal("Flush with failing writes = nil, want an error")
	}
	fx.failWrites(t, false)
	flush(t, rec)
	if got := fx.report(t, "demo", 2).Totals; got.Views != 2 || got.Visitors != 2 {
		t.Errorf("Report.Totals = %+v, want the 2 views of 2 visitors of the day before", got)
	}
	if n := views.SketchBytes(rec); n != 0 {
		t.Errorf("the recorder holds %d bytes of sketches after writing the day before's, want none", n)
	}
}

// A window that ended while the server was down takes its seed and sketches with it at the start, not at
// the first flush after it.
func TestRecorderLoadForgets(t *testing.T) {
	fx := newFixture(t, "demo")
	rec := fx.recorder(views.RecorderOptions{})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1"))
	flush(t, rec)

	fx.clock.Add(24 * time.Hour)
	fx.load(t, fx.recorder(views.RecorderOptions{}))
	if seeds, sketches := fx.seeds(t); len(seeds) != 0 || sketches != 0 {
		t.Errorf("after a start on the day after: seeds %v and %d days of sketches, want none", seeds, sketches)
	}
	if got := fx.report(t, "demo", 2).Totals; got.Views != 1 || got.Visitors != 1 {
		t.Errorf("Report.Totals = %+v, want the day before's view and visitor kept", got)
	}
}

// With analytics off nothing flushes, so the start deletes what tells visitors apart: the seed, and the
// sketches a window of a day would have dropped.
func TestForget(t *testing.T) {
	tests := []struct {
		name         string
		window       string
		wantSketches int
	}{
		{"a window of a day", views.WindowDay, 0},
		{"a window of a month", views.WindowMonth, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t, "demo")
			cfg := views.Config{VisitorWindow: tt.window, Timezone: "UTC"}
			rec := fx.recorder(views.RecorderOptions{Config: cfg})
			rec.Record(pageRequest(), fx.hit("demo", "index.html", gate.Access{Via: gate.ViaPublic}, "192.0.2.1"))
			flush(t, rec)
			if err := views.Forget(t.Context(), fx.db, cfg); err != nil {
				t.Fatalf("Forget: %v", err)
			}
			if seeds, sketches := fx.seeds(t); len(seeds) != 0 || sketches != tt.wantSketches {
				t.Errorf("after Forget: seeds %v and %d days of sketches, want no seed and %d", seeds, sketches, tt.wantSketches)
			}
			if got := fx.report(t, "demo", 1).Totals; got.Views != 1 || got.Visitors != 1 {
				t.Errorf("Report.Totals = %+v, want the view and visitor kept", got)
			}
		})
	}
}

// A window changed during a day starts a new seed: the day keeps the count of before the change, its
// sketch is of after it, and the unique visitors are no fewer than the day's.
func TestRecorderWindowChanged(t *testing.T) {
	fx := newFixture(t, "demo")
	public := gate.Access{Via: gate.ViaPublic}
	rec := fx.recorder(views.RecorderOptions{})
	for _, ip := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"} {
		rec.Record(pageRequest(), fx.hit("demo", "index.html", public, ip))
	}
	flush(t, rec)
	before, _ := fx.seeds(t)

	cfg := views.Config{VisitorWindow: views.WindowMonth, Timezone: "UTC", Retention: units.Duration(366 * 24 * time.Hour)}
	rec = fx.recorder(views.RecorderOptions{Config: cfg})
	fx.load(t, rec)
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	flush(t, rec)
	if after, _ := fx.seeds(t); len(after) != 1 || after[0] == before[0] {
		t.Errorf("seeds after the window changed = %v, were %v; want a new one alone", after, before)
	}
	r, err := fx.service(cfg).Report(t.Context(), admin, "demo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Totals.Visitors != 3 || r.UniqueVisitors == nil || *r.UniqueVisitors != 3 {
		t.Errorf("Report = %d daily visitors, unique %v; want 3 and 3: the day's count of before the change", r.Totals.Visitors, r.UniqueVisitors)
	}

	// Back to a day: the sketches of the days before go with the first flush of a day.
	fx.clock.Add(24 * time.Hour)
	rec = fx.recorder(views.RecorderOptions{})
	rec.Record(pageRequest(), fx.hit("demo", "index.html", public, "192.0.2.1"))
	flush(t, rec)
	if _, sketches := fx.seeds(t); sketches != 1 {
		t.Errorf("%d days of sketches after a flush with a window of a day, want the day's alone", sketches)
	}
}

// A day counted without a sketch, as before the window was a month, adds its daily visitors to the unique.
func TestServiceUniqueWithoutSketch(t *testing.T) {
	fx := newFixture(t, "demo")
	id := fx.ids["demo"]
	today := views.Day(start, time.UTC)
	fx.add(t, views.Batch{Visitors: []views.VisitorCount{
		{ArtifactID: id, Day: today.AddDate(0, 0, -2), Visitors: 4},
		{ArtifactID: id, Day: today.AddDate(0, 0, -1), Visitors: 2, Seed: 7, Sketch: views.SketchOf(1<<40, 2<<40)},
		{ArtifactID: id, Day: today, Visitors: 2, Seed: 7, Sketch: views.SketchOf(2<<40, 3<<40)},
		{Day: today, Visitors: 2, Seed: 7, Sketch: views.SketchOf(2<<40, 3<<40)},
	}})
	cfg := views.Config{VisitorWindow: views.WindowMonth, Timezone: "UTC", Retention: units.Duration(366 * 24 * time.Hour)}
	r, err := fx.service(cfg).Report(t.Context(), admin, "demo", 3)
	if err != nil {
		t.Fatal(err)
	}
	if r.Totals.Visitors != 8 || r.UniqueVisitors == nil || *r.UniqueVisitors != 7 {
		t.Errorf("Report = %d daily visitors, unique %v; want 8, and 7 unique: 4 of the day without a sketch and 3 of the two with", r.Totals.Visitors, r.UniqueVisitors)
	}
}
