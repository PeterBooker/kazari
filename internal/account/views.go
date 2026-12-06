package account

import (
	"context"
	"errors"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/theme"
	"github.com/PeterBooker/kazari/internal/views"
)

// Views is implemented by views.Service; without one the pages say nothing of views.
type Views interface {
	DefaultRange() int
	Summary(ctx context.Context, actor artifact.Actor, scope views.Scope, days int) (*views.Summary, error)
	Sums(ctx context.Context, slugs []string, days int) (map[string]views.Totals, error)
	Report(ctx context.Context, actor artifact.Actor, slug string, days int) (*views.Report, error)
}

// pageViews is a page's views for its owner: never who opened it.
type pageViews struct {
	Days      int
	Chart     theme.Chart
	Total     views.Totals
	Previous  *views.Totals
	Files     []views.FileViews
	Links     []views.LinkViews
	Versions  []views.VersionViews
	Referrers []views.ReferrerViews
}

// ownViews is nil without views, and for a page the actor may not read the views of.
func (s *server) ownViews(ctx context.Context, actor artifact.Actor, slug string) (*pageViews, error) {
	if s.d.Views == nil {
		return nil, nil
	}
	days := s.d.Views.DefaultRange()
	r, err := s.d.Views.Report(ctx, actor, slug, days)
	if errors.Is(err, artifact.ErrForbidden) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &pageViews{Days: days, Chart: views.Chart(r.Days), Total: r.Totals, Previous: r.Previous, Files: r.Files,
		Links: r.Links, Versions: r.Versions, Referrers: r.Referrers}, nil
}

// pageSums are the views of each listed page and of all the actor's pages, over the default range; nil without views.
func (s *server) pageSums(ctx context.Context, actor artifact.Actor, pages []artifact.Artifact) (map[string]views.Totals, *views.Totals, error) {
	if s.d.Views == nil {
		return nil, nil, nil
	}
	days := s.d.Views.DefaultRange()
	slugs := make([]string, len(pages))
	for i, a := range pages {
		slugs[i] = a.Slug
	}
	sums, err := s.d.Views.Sums(ctx, slugs, days)
	if err != nil {
		return nil, nil, err
	}
	all, err := s.d.Views.Summary(ctx, actor, views.ScopeMine, days)
	if err != nil {
		return nil, nil, err
	}
	return sums, &all.Totals, nil
}
