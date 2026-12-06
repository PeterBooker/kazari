package dashboard

import (
	"context"
	"fmt"
	"html/template"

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
	if len(days) == 0 {
		return viewChart{}
	}
	bars := make([]theme.Bar, len(days))
	var peak, total int64
	for i, d := range days {
		bars[i] = theme.Bar{Value: d.Views, Title: d.Day.Format("2 Jan") + ": " + howMany(d.Views, "view") + ", " + howMany(d.Visitors, "visitor")}
		peak = max(peak, d.Views)
		total += d.Views
	}
	from, to := days[0].Day.Format(dayLayout), days[len(days)-1].Day.Format(dayLayout)
	label := fmt.Sprintf("Views a day from %s to %s: %s in all, at most %s on one day.", from, to, howMany(total, "view"), howMany(peak, "view"))
	return viewChart{Chart: theme.NewChart(bars, label, from, to), Days: days}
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
	p := viewsPanel{Days: days, Chart: newViewChart(sum.Days), Total: sum.Totals, Top: sum.Top[:min(len(sum.Top), overviewTop)]}
	n := len(sum.Days)
	p.Week = sumDays(sum.Days[max(0, n-7):])
	p.LastWeek = sumDays(sum.Days[max(0, n-14):max(0, n-7)])
	return p, nil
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
	Off     bool
	Days    int
	Chart   viewChart
	Total   views.Totals
	Files   []views.FileViews
	Readers []views.Reader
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
	return pageViews{Days: days, Chart: newViewChart(rep.Days), Total: rep.Totals, Files: rep.Files, Readers: rep.Readers,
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
