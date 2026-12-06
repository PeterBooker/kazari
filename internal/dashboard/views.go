package dashboard

import (
	"context"
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/views"
)

const overviewTop = 5

// Chart geometry in viewBox units: a slot per day, a bar inside it, a plot this high above the baseline.
const (
	chartSlot   = 12
	chartWidth  = 10
	chartHeight = 80
	chartRadius = 2
)

type chartBar struct {
	X     int // the left of the day's slot, which takes the pointer
	Path  string
	Title string
}

type viewChart struct {
	Width, Height, Slot int
	Bars                []chartBar
	// Label is read by a screen reader.
	Label    string
	From, To time.Time
	Days     []views.DayTotals
}

func newViewChart(days []views.DayTotals) viewChart {
	c := viewChart{Width: len(days) * chartSlot, Height: chartHeight, Slot: chartSlot, Days: days}
	if len(days) == 0 {
		return c
	}
	c.From, c.To = days[0].Day, days[len(days)-1].Day
	var peak, total int64
	for _, d := range days {
		peak = max(peak, d.Views)
		total += d.Views
	}
	for i, d := range days {
		b := chartBar{X: i * chartSlot, Title: d.Day.Format("2 Jan") + ": " + howMany(d.Views, "view") + ", " + howMany(d.Visitors, "visitor")}
		if d.Views > 0 {
			// A day with a view never draws flatter than the radius.
			h := max(float64(chartRadius), float64(d.Views)/float64(peak)*chartHeight)
			b.Path = barPath(float64(i*chartSlot+(chartSlot-chartWidth)/2), chartHeight-h, chartWidth, h)
		}
		c.Bars = append(c.Bars, b)
	}
	c.Label = fmt.Sprintf("Views a day from %s to %s: %s in all, at most %s on one day.",
		c.From.Format(dayLayout), c.To.Format(dayLayout), howMany(total, "view"), howMany(peak, "view"))
	return c
}

func barPath(x, y, w, h float64) string {
	r := min(float64(chartRadius), h/2, w/2)
	n := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	var b strings.Builder
	base := y + h
	b.WriteString("M" + n(x) + "," + n(base))
	b.WriteString("V" + n(y+r))
	b.WriteString("Q" + n(x) + "," + n(y) + " " + n(x+r) + "," + n(y))
	b.WriteString("H" + n(x+w-r))
	b.WriteString("Q" + n(x+w) + "," + n(y) + " " + n(x+w) + "," + n(y+r))
	b.WriteString("V" + n(base) + "Z")
	return b.String()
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
