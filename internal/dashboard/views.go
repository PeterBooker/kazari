package dashboard

import (
	"context"
	"fmt"
	"html/template"
	"slices"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/theme"
	"github.com/PeterBooker/kazari/internal/views"
)

const overviewTop = 5

// viewChart is a chart of the days' views, with the days for the table under it.
type viewChart struct {
	theme.Chart
	Days []views.DayTotals
}

func newViewChart(days []views.DayTotals) viewChart {
	return viewChart{Chart: views.Chart(days), Days: days}
}

type viewsPanel struct {
	Off            bool
	Days           int
	Chart          viewChart
	Total          views.Totals
	Week, LastWeek views.Totals
	Top            []views.ArtifactTotals
}

func (s *server) viewsPanel(ctx context.Context, actor artifact.Actor) (viewsPanel, error) {
	if s.d.Views == nil {
		return viewsPanel{Off: true}, nil
	}
	days := s.d.Views.DefaultRange()
	sum, err := s.d.Views.Summary(ctx, actor, views.ScopeInstance, days)
	if err != nil {
		return viewsPanel{}, err
	}
	byDay := onceADay(sum.Days)
	p := viewsPanel{Days: days, Chart: newViewChart(byDay), Total: sumDays(byDay), Top: sum.Top[:min(len(sum.Top), overviewTop)]}
	n := len(byDay)
	p.Week = sumDays(byDay[max(0, n-7):])
	p.LastWeek = sumDays(byDay[max(0, n-14):max(0, n-7)])
	return p, nil
}

// onceADay counts the instance's visitors once a day where the day kept that count, so one person on two
// pages is one visitor; older days keep each page's visitors added up.
func onceADay(days []views.DayTotals) []views.DayTotals {
	out := slices.Clone(days)
	for i := range out {
		if v := out[i].InstanceVisitors; v != nil {
			out[i].Visitors = *v
		}
	}
	return out
}

func sumDays(days []views.DayTotals) views.Totals {
	var t views.Totals
	for _, d := range days {
		t.Views += d.Views
		t.Visitors += d.Visitors
		t.MemberViews += d.MemberViews
		t.LinkViews += d.LinkViews
	}
	return t
}

type pageViews struct {
	Off   bool
	Days  int
	Chart viewChart
	Total views.Totals
	// Unique is the visitors counted once a calendar month, where the instance keeps them.
	Unique    *int64
	Previous  *views.Totals
	Files     []views.FileViews
	Links     []views.LinkViews
	Versions  []views.VersionViews
	Referrers []views.ReferrerViews
	Readers   []views.Reader
	// Members is a members page, the one kind that records its readers.
	Members    bool
	ReadersOff bool
}

func (s *server) pageViews(ctx context.Context, actor artifact.Actor, slug string, members bool) (pageViews, error) {
	if s.d.Views == nil {
		return pageViews{Off: true}, nil
	}
	days := s.d.Views.DefaultRange()
	rep, err := s.d.Views.Report(ctx, actor, slug, days)
	if err != nil {
		return pageViews{}, err
	}
	return pageViews{Days: days, Chart: newViewChart(rep.Days), Total: rep.Totals, Unique: rep.UniqueVisitors, Previous: rep.Previous, Files: rep.Files,
		Links: rep.Links, Versions: rep.Versions, Referrers: rep.Referrers, Readers: rep.Readers,
		Members: members, ReadersOff: !s.o.Analytics.Readers}, nil
}

func trend(now, before int64) string {
	switch {
	case before == 0 && now == 0:
		return "none in the week before either"
	case before == 0:
		return "none in the week before"
	case now == before:
		return "the same as the week before"
	}
	pct := (now - before) * 100 / before
	if pct > 0 {
		return fmt.Sprintf("up %d%% on the week before", pct)
	}
	if pct == 0 {
		return "about the same as the week before"
	}
	return fmt.Sprintf("down %d%% on the week before", -pct)
}

var viewFuncs = template.FuncMap{
	"trend": trend,
}
