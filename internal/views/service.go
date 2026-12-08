package views

import (
	"context"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/db"
)

const MaxDays = 366

// DefaultDays is the range a caller that names none gets, within the retention.
const DefaultDays = 30

const (
	TopArtifacts = 10
	TopFiles     = 10
	TopHosts     = 10
	MaxReaders   = 100
)

// Artifacts finds a page the actor can read: not found when it cannot, forbidden outside a key's slugs.
type Artifacts interface {
	Get(ctx context.Context, actor artifact.Actor, slug string) (*artifact.Artifact, []artifact.Version, error)
}

// Scope is which pages a summary covers.
type Scope string

const (
	// ScopeMine is the pages the actor owns, within its key's slugs.
	ScopeMine Scope = "mine"
	// ScopeInstance is every page, for an admin.
	ScopeInstance Scope = "instance"
)

// ParseScope reads "" as ScopeMine.
func ParseScope(s string) (Scope, error) {
	switch Scope(s) {
	case "", ScopeMine:
		return ScopeMine, nil
	case ScopeInstance:
		return ScopeInstance, nil
	}
	return "", artifact.Errorf(artifact.ErrInvalidArgument, "scope must be %q or %q", ScopeMine, ScopeInstance)
}

// Options: a zero Retention keeps MaxDays.
type Options struct {
	Config
	Now func() time.Time // default time.Now
}

// Service reads the counts back. A page's numbers are its owner's and the admins'; who opened it, the admins' alone.
type Service struct {
	store *store
	arts  Artifacts
	opts  Options
	loc   *time.Location
}

func New(d *db.DB, arts Artifacts, o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Retention <= 0 {
		o.Retention = DefaultConfig().Retention
	}
	return &Service{store: &store{db: d}, arts: arts, opts: o, loc: o.Location()}
}

type Summary struct {
	Scope    Scope
	From, To time.Time // To is the day after the last one
	// Days is oldest first, zero on days without views.
	Days   []DayTotals
	Totals Totals
	// InstanceVisitors adds up the days' InstanceVisitors, over the days that have them.
	InstanceVisitors *int64
	// UniqueVisitors is the instance's visitors in the range, each once a window: set in an instance
	// summary where analytics.visitor_window is longer than a day.
	UniqueVisitors *int64
	// Previous is the as many days before From, nil where they reach past the retention.
	Previous *Totals
	Top      []ArtifactTotals
}

// Report's Readers is nil for an actor who may not see them.
type Report struct {
	Slug     string
	From, To time.Time
	Days     []DayTotals
	Totals   Totals
	// UniqueVisitors is the page's visitors in the range, each once a window: set where
	// analytics.visitor_window is longer than a day.
	UniqueVisitors *int64
	Previous       *Totals
	Files          []FileViews
	Links          []LinkViews
	Versions       []VersionViews
	Referrers      []ReferrerViews
	Readers        []Reader
}

func (s *Service) MaxRange() int {
	n := int(s.opts.Retention.Std() / (24 * time.Hour))
	return max(1, min(n, MaxDays))
}

// DefaultRange is DefaultDays, or the retention where that is shorter.
func (s *Service) DefaultRange() int { return min(DefaultDays, s.MaxRange()) }

// Range returns the last days days, today included.
func (s *Service) Range(days int) (from, to time.Time, err error) {
	if days < 1 || days > s.MaxRange() {
		return time.Time{}, time.Time{}, artifact.Errorf(artifact.ErrInvalidArgument, "days must be between 1 and %d", s.MaxRange())
	}
	to = AddDays(Day(s.opts.Now(), s.loc), 1)
	return AddDays(to, -days), to, nil
}

func (s *Service) Summary(ctx context.Context, actor artifact.Actor, scope Scope, days int) (*Summary, error) {
	f, err := filterFor(actor, scope)
	if err != nil {
		return nil, err
	}
	from, to, err := s.Range(days)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.SummaryDays(ctx, f, from, to)
	if err != nil {
		return nil, fmt.Errorf("views: summary: %w", err)
	}
	top, err := s.store.TopArtifacts(ctx, f, from, to, TopArtifacts)
	if err != nil {
		return nil, fmt.Errorf("views: summary: %w", err)
	}
	sum := &Summary{Scope: scope, From: from, To: to, Days: s.fill(rows, from, to), Top: top}
	sum.Totals = total(sum.Days)
	if before, ok := s.previous(from, days); ok {
		rows, err := s.store.SummaryDays(ctx, f, before, from)
		if err != nil {
			return nil, fmt.Errorf("views: summary: %w", err)
		}
		sum.Previous = new(total(rows))
	}
	if scope == ScopeInstance && f.all() {
		counts, err := s.store.InstanceVisitors(ctx, from, to)
		if err != nil {
			return nil, fmt.Errorf("views: summary: %w", err)
		}
		sum.InstanceVisitors = s.setInstance(sum.Days, counts)
		if s.opts.VisitorWindow == WindowMonth {
			days, err := s.store.InstanceVisitorDays(ctx, from, to)
			if err != nil {
				return nil, fmt.Errorf("views: summary: %w", err)
			}
			sum.UniqueVisitors = new(unique(days))
		}
	}
	return sum, nil
}

func filterFor(actor artifact.Actor, scope Scope) (filter, error) {
	switch scope {
	case ScopeInstance:
		if !actor.Admin {
			return filter{}, artifact.Errorf(artifact.ErrForbidden, "the views of the whole instance are for admins")
		}
		return filter{slugs: actor.Slugs}, nil
	case ScopeMine:
		return filter{owner: actor.Handle, mine: true, slugs: actor.Slugs}, nil
	}
	return filter{}, artifact.Errorf(artifact.ErrInvalidArgument, "scope must be %q or %q", ScopeMine, ScopeInstance)
}

// Report is for the page's owner and the admins; Readers only for an admin, with readers on.
func (s *Service) Report(ctx context.Context, actor artifact.Actor, slug string, days int) (*Report, error) {
	if err := s.mayRead(ctx, actor, slug); err != nil {
		return nil, err
	}
	from, to, err := s.Range(days)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.ArtifactDays(ctx, slug, from, to)
	if err != nil {
		return nil, fmt.Errorf("views: report %s: %w", slug, err)
	}
	r := &Report{Slug: slug, From: from, To: to, Days: s.fill(rows, from, to)}
	if r.Files, err = s.store.TopPaths(ctx, slug, from, to, TopFiles); err != nil {
		return nil, fmt.Errorf("views: report %s: %w", slug, err)
	}
	if r.Links, err = s.store.Links(ctx, slug, from, to); err != nil {
		return nil, fmt.Errorf("views: report %s: %w", slug, err)
	}
	for i := range r.Links {
		r.Links[i].First, r.Links[i].Last = Day(r.Links[i].First, s.loc), Day(r.Links[i].Last, s.loc)
	}
	if r.Versions, err = s.store.Versions(ctx, slug, from, to); err != nil {
		return nil, fmt.Errorf("views: report %s: %w", slug, err)
	}
	if r.Referrers, err = s.store.TopReferrers(ctx, slug, from, to, TopHosts); err != nil {
		return nil, fmt.Errorf("views: report %s: %w", slug, err)
	}
	if before, ok := s.previous(from, days); ok {
		rows, err := s.store.ArtifactDays(ctx, slug, before, from)
		if err != nil {
			return nil, fmt.Errorf("views: report %s: %w", slug, err)
		}
		r.Previous = new(total(rows))
	}
	if actor.Admin && s.opts.Readers {
		if r.Readers, err = s.store.Readers(ctx, slug, from, to, MaxReaders); err != nil {
			return nil, fmt.Errorf("views: report %s: %w", slug, err)
		}
		if r.Readers == nil {
			r.Readers = []Reader{}
		}
	}
	r.Totals = total(r.Days)
	if s.opts.VisitorWindow == WindowMonth {
		days, err := s.store.ArtifactVisitors(ctx, slug, from, to)
		if err != nil {
			return nil, fmt.Errorf("views: report %s: %w", slug, err)
		}
		r.UniqueVisitors = new(unique(days))
	}
	return r, nil
}

// previous starts the days days before from, when the retention still holds them.
func (s *Service) previous(from time.Time, days int) (time.Time, bool) {
	if 2*days > s.MaxRange() {
		return time.Time{}, false
	}
	return AddDays(from, -days), true
}

// mayRead checks the actor reaches the page, then that it is theirs or they are an admin.
func (s *Service) mayRead(ctx context.Context, actor artifact.Actor, slug string) error {
	a, _, err := s.arts.Get(ctx, actor, slug)
	if err != nil {
		return err
	}
	if !actor.Admin && a.OwnerHandle != actor.Handle {
		return artifact.Errorf(artifact.ErrForbidden, "the views of %s are for its owner and the admins", slug)
	}
	return nil
}

// Sums is for callers that have already chosen the slugs the actor may see; a slug without views has no entry.
func (s *Service) Sums(ctx context.Context, slugs []string, days int) (map[string]Totals, error) {
	from, to, err := s.Range(days)
	if err != nil {
		return nil, err
	}
	if len(slugs) == 0 {
		return map[string]Totals{}, nil
	}
	m, err := s.store.ArtifactSums(ctx, slugs, from, to)
	if err != nil {
		return nil, fmt.Errorf("views: sums: %w", err)
	}
	return m, nil
}

// Count sets Views30d on the artifacts p owns, or on every one for an admin, over the default range.
func (s *Service) Count(ctx context.Context, p auth.Principal, items []artifact.View) error {
	var slugs []string
	for _, a := range items {
		if p.Admin || a.Owner == p.Handle {
			slugs = append(slugs, a.Slug)
		}
	}
	if len(slugs) == 0 {
		return nil
	}
	sums, err := s.Sums(ctx, slugs, s.DefaultRange())
	if err != nil {
		return err
	}
	for i := range items {
		items[i].Views30d = sums[items[i].Slug].Views
	}
	return nil
}

func (s *Service) Prune(ctx context.Context) (int64, error) {
	before := Day(s.opts.Now(), s.loc).Add(-s.opts.Retention.Std())
	n, err := s.store.PruneViews(ctx, before)
	if err != nil {
		return n, fmt.Errorf("views: prune: %w", err)
	}
	return n, nil
}

// unique counts the visitors of days once for each seed they were hashed under: sketches of one seed are
// merged, and a day without a sketch adds its own count, as a day under a seed of its own does. A seed's
// visitors are no fewer than those of its busiest day: a day whose seed changed keeps the count of
// before the change and the sketch of after it.
func unique(days []visitorDay) int64 {
	type group struct {
		sk      sketch
		busiest int64
	}
	var n int64
	merged := map[int64]*group{}
	for _, d := range days {
		sk, err := decodeSketch(d.sketch)
		if err != nil || !d.seed.Valid {
			n += d.visitors
			continue
		}
		g := merged[d.seed.Int64]
		if g == nil {
			g = &group{}
			merged[d.seed.Int64] = g
		}
		g.sk.merge(&sk)
		g.busiest = max(g.busiest, d.visitors)
	}
	for _, g := range merged {
		n += max(g.sk.count(), g.busiest)
	}
	return n
}

// fill adds up rows that fall on one day, as days counted in another time zone do.
func (s *Service) fill(rows []DayTotals, from, to time.Time) []DayTotals {
	byDay := make(map[int64]Totals, len(rows))
	for _, r := range rows {
		k := Day(r.Day, s.loc).UnixNano()
		byDay[k] = byDay[k].add(r.Totals)
	}
	var out []DayTotals
	for d := from; d.Before(to); d = AddDays(d, 1) {
		out = append(out, DayTotals{Day: d, Totals: byDay[d.UnixNano()]})
	}
	return out
}

// setInstance sets the visitors of the days that have them, and returns their sum; nil when none do.
func (s *Service) setInstance(days []DayTotals, counts []InstanceCount) *int64 {
	if len(counts) == 0 {
		return nil
	}
	byDay := make(map[int64]int64, len(counts))
	for _, c := range counts {
		byDay[Day(c.Day, s.loc).UnixNano()] += c.Visitors
	}
	var sum int64
	for i := range days {
		if n, ok := byDay[days[i].Day.UnixNano()]; ok {
			days[i].InstanceVisitors = new(n)
			sum += n
		}
	}
	return &sum
}

func total(days []DayTotals) Totals {
	var t Totals
	for _, d := range days {
		t = t.add(d.Totals)
	}
	return t
}
