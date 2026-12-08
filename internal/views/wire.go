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
// InstanceVisitors adds up the days that have them. UniqueVisitors, in an instance
// summary with analytics.visitor_window month, counts each visitor of the instance
// once a calendar month.
type SummaryTotals struct {
	Totals
	InstanceVisitors *int64 `json:"instance_visitors,omitempty"`
	UniqueVisitors   *int64 `json:"unique_visitors,omitempty"`
}

// SummaryView is GET /views: the views of the pages in Scope (mine or instance)
// from From to To, both YYYY-MM-DD and included, a day each in Days, the most
// viewed artifacts in Top.
type SummaryView struct {
	Scope  Scope         `json:"scope"`
	From   string        `json:"from"`
	To     string        `json:"to"`
	Days   []DayView     `json:"days"`
	Totals SummaryTotals `json:"totals"`
	// Previous is the as many days before From, left out where they reach past the retention.
	Previous *Totals          `json:"previous,omitempty"`
	Top      []ArtifactTotals `json:"top"`
}

// ReportView is GET /artifacts/{slug}/views. Readers, for admins alone, are those
// last seen in the range, the latest first. UniqueVisitors, with
// analytics.visitor_window month, counts each visitor once a calendar month.
type ReportView struct {
	Slug           string      `json:"slug"`
	From           string      `json:"from"`
	To             string      `json:"to"`
	Days           []DayView   `json:"days"`
	Totals         Totals      `json:"totals"`
	UniqueVisitors *int64      `json:"unique_visitors,omitempty"`
	Previous       *Totals     `json:"previous,omitempty"`
	Files          []FileViews `json:"files"`
	// Links are the share links opened in the range, the most viewed first; Versions the versions, newest first.
	Links     []LinkView      `json:"links"`
	Versions  []VersionViews  `json:"versions"`
	Referrers []ReferrerViews `json:"referrers"`
	Readers   []Reader        `json:"readers,omitzero"`
}

// LinkView is a share link's views in the range: Visitors are daily visitors through it, added up; FirstDay
// and LastDay the first and last day it was opened, YYYY-MM-DD.
type LinkView struct {
	Prefix   string `json:"prefix"`
	Label    string `json:"label"`
	Views    int64  `json:"views"`
	Visitors int64  `json:"visitors"`
	FirstDay string `json:"first_day"`
	LastDay  string `json:"last_day"`
}

// View names the range by its last day, not the day after it.
func (s *Summary) View() SummaryView {
	return SummaryView{
		Scope: s.Scope, From: s.From.Format(dateLayout), To: AddDays(s.To, -1).Format(dateLayout),
		Days: dayViews(s.Days), Totals: SummaryTotals{Totals: s.Totals, InstanceVisitors: s.InstanceVisitors, UniqueVisitors: s.UniqueVisitors}, Previous: s.Previous, Top: append(make([]ArtifactTotals, 0, len(s.Top)), s.Top...),
	}
}

func (r *Report) View() ReportView {
	return ReportView{
		Slug: r.Slug, From: r.From.Format(dateLayout), To: AddDays(r.To, -1).Format(dateLayout),
		Days: dayViews(r.Days), Totals: r.Totals, UniqueVisitors: r.UniqueVisitors, Previous: r.Previous,
		Files: append(make([]FileViews, 0, len(r.Files)), r.Files...), Links: linkViews(r.Links),
		Versions:  append(make([]VersionViews, 0, len(r.Versions)), r.Versions...),
		Referrers: append(make([]ReferrerViews, 0, len(r.Referrers)), r.Referrers...), Readers: r.Readers,
	}
}

func linkViews(links []LinkViews) []LinkView {
	out := make([]LinkView, 0, len(links))
	for _, l := range links {
		out = append(out, LinkView{Prefix: l.Prefix, Label: l.Label, Views: l.Views, Visitors: l.Visitors,
			FirstDay: l.First.Format(dateLayout), LastDay: l.Last.Format(dateLayout)})
	}
	return out
}

func dayViews(days []DayTotals) []DayView {
	out := make([]DayView, 0, len(days))
	for _, d := range days {
		out = append(out, DayView{Day: d.Day.Format(dateLayout), Totals: d.Totals, InstanceVisitors: d.InstanceVisitors})
	}
	return out
}
