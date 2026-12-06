package views

import "time"

// dateLayout: the wire names days, not instants.
const dateLayout = time.DateOnly

// DayView is one day's views; Day is YYYY-MM-DD. Visitors are the day's visitors of
// each page added up, so one person on two pages counts twice; InstanceVisitors,
// in an instance summary of a day since it was counted, counts them once.
type DayView struct {
	Day string `json:"day"`
	Totals
	InstanceVisitors *int64 `json:"instance_visitors,omitempty"`
}

// SummaryTotals' Visitors are daily visitors added up across days and pages;
// InstanceVisitors adds up the days that have them.
type SummaryTotals struct {
	Totals
	InstanceVisitors *int64 `json:"instance_visitors,omitempty"`
}

// SummaryView is GET /views: the views of the pages in Scope (mine or instance)
// from From to To, both YYYY-MM-DD and included, a day each in Days, the most
// viewed artifacts in Top.
type SummaryView struct {
	Scope  Scope            `json:"scope"`
	From   string           `json:"from"`
	To     string           `json:"to"`
	Days   []DayView        `json:"days"`
	Totals SummaryTotals    `json:"totals"`
	Top    []ArtifactTotals `json:"top"`
}

// ReportView is GET /artifacts/{slug}/views. Readers, for admins alone, are those
// last seen in the range, the latest first.
type ReportView struct {
	Slug    string      `json:"slug"`
	From    string      `json:"from"`
	To      string      `json:"to"`
	Days    []DayView   `json:"days"`
	Totals  Totals      `json:"totals"`
	Files   []FileViews `json:"files"`
	Readers []Reader    `json:"readers,omitzero"`
}

// View names the range by its last day, not the day after it.
func (s *Summary) View() SummaryView {
	return SummaryView{
		Scope: s.Scope, From: s.From.Format(dateLayout), To: s.To.AddDate(0, 0, -1).Format(dateLayout),
		Days: dayViews(s.Days), Totals: SummaryTotals{Totals: s.Totals, InstanceVisitors: s.InstanceVisitors}, Top: append(make([]ArtifactTotals, 0, len(s.Top)), s.Top...),
	}
}

func (r *Report) View() ReportView {
	return ReportView{
		Slug: r.Slug, From: r.From.Format(dateLayout), To: r.To.AddDate(0, 0, -1).Format(dateLayout),
		Days: dayViews(r.Days), Totals: r.Totals,
		Files: append(make([]FileViews, 0, len(r.Files)), r.Files...), Readers: r.Readers,
	}
}

func dayViews(days []DayTotals) []DayView {
	out := make([]DayView, 0, len(days))
	for _, d := range days {
		out = append(out, DayView{Day: d.Day.Format(dateLayout), Totals: d.Totals, InstanceVisitors: d.InstanceVisitors})
	}
	return out
}
