package views

import (
	"context"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
)

const MaxDays = 366

// DefaultDays is the range a caller that names none gets, within the retention.
const DefaultDays = 30

const (
	TopArtifacts = 10
	TopFiles     = 10
	MaxReaders   = 100
)

// Options: a zero Retention keeps MaxDays.
type Options struct {
	Config
	Now func() time.Time // default time.Now
}

type Service struct {
	store *store
	opts  Options
}

func New(d *db.DB, o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Retention <= 0 {
		o.Retention = DefaultConfig().Retention
	}
	return &Service{store: &store{db: d}, opts: o}
}

type Summary struct {
	From, To time.Time // To is the day after the last one
	// Days is oldest first, zero on days without views.
	Days   []DayTotals
	Totals Totals
	Top    []ArtifactTotals
}

type Report struct {
	Slug     string
	From, To time.Time
	Days     []DayTotals
	Totals   Totals
	Files    []FileViews
	Readers  []Reader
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
	to = Day(s.opts.Now()).AddDate(0, 0, 1)
	return to.AddDate(0, 0, -days), to, nil
}

func (s *Service) Summary(ctx context.Context, days int) (*Summary, error) {
	from, to, err := s.Range(days)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.InstanceDays(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("views: summary: %w", err)
	}
	top, err := s.store.TopArtifacts(ctx, from, to, TopArtifacts)
	if err != nil {
		return nil, fmt.Errorf("views: summary: %w", err)
	}
	sum := &Summary{From: from, To: to, Days: fill(rows, from, to), Top: top}
	sum.Totals = total(sum.Days)
	return sum, nil
}

func (s *Service) Report(ctx context.Context, slug string, days int) (*Report, error) {
	from, to, err := s.Range(days)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.ArtifactDays(ctx, slug, from, to)
	if err != nil {
		return nil, fmt.Errorf("views: report %s: %w", slug, err)
	}
	files, err := s.store.TopPaths(ctx, slug, from, to, TopFiles)
	if err != nil {
		return nil, fmt.Errorf("views: report %s: %w", slug, err)
	}
	readers, err := s.store.Readers(ctx, slug, from, to, MaxReaders)
	if err != nil {
		return nil, fmt.Errorf("views: report %s: %w", slug, err)
	}
	r := &Report{Slug: slug, From: from, To: to, Days: fill(rows, from, to), Files: files, Readers: readers}
	r.Totals = total(r.Days)
	return r, nil
}

// A slug without views has no entry.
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

func (s *Service) Prune(ctx context.Context) (int64, error) {
	before := Day(s.opts.Now()).Add(-s.opts.Retention.Std())
	n, err := s.store.PruneViews(ctx, before)
	if err != nil {
		return n, fmt.Errorf("views: prune: %w", err)
	}
	return n, nil
}

func fill(rows []DayTotals, from, to time.Time) []DayTotals {
	byDay := make(map[int64]Totals, len(rows))
	for _, r := range rows {
		byDay[Day(r.Day).UnixNano()] = r.Totals
	}
	var out []DayTotals
	for d := from; d.Before(to); d = d.AddDate(0, 0, 1) {
		out = append(out, DayTotals{Day: d, Totals: byDay[d.UnixNano()]})
	}
	return out
}

func total(days []DayTotals) Totals {
	var t Totals
	for _, d := range days {
		t.Views += d.Views
		t.Visitors += d.Visitors
		t.MemberViews += d.MemberViews
		t.LinkViews += d.LinkViews
	}
	return t
}
