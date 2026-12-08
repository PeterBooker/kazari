package views_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/views"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

func TestViews(t *testing.T) {
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 2)
	totals := views.Totals{Views: 3, Visitors: 2, MemberViews: 1, LinkViews: 1}
	days := []views.DayTotals{{Day: from, Totals: totals}, {Day: from.AddDate(0, 0, 1), Totals: totals}}
	wantDays := []views.DayView{{Day: "2026-10-01", Totals: totals}, {Day: "2026-10-02", Totals: totals}}
	instanceDays := []views.DayTotals{{Day: from, Totals: totals, InstanceVisitors: new(int64(1))}, {Day: from.AddDate(0, 0, 1), Totals: totals, InstanceVisitors: new(int64(2))}}
	wantInstanceDays := []views.DayView{{Day: "2026-10-01", Totals: totals, InstanceVisitors: new(int64(1))}, {Day: "2026-10-02", Totals: totals, InstanceVisitors: new(int64(2))}}

	before := views.Totals{Views: 1, Visitors: 1, MemberViews: 1, LinkViews: 1}
	summary := (&views.Summary{Scope: views.ScopeInstance, InstanceVisitors: new(int64(3)), UniqueVisitors: new(int64(2)), From: from, To: to, Days: instanceDays,
		Totals: totals, Previous: &before, Top: []views.ArtifactTotals{{Slug: "demo", Totals: totals}}}).View()
	wantSummary := views.SummaryView{Scope: views.ScopeInstance, From: "2026-10-01", To: "2026-10-02", Days: wantInstanceDays,
		Totals: views.SummaryTotals{Totals: totals, InstanceVisitors: new(int64(3)), UniqueVisitors: new(int64(2))}, Previous: &before,
		Top: []views.ArtifactTotals{{Slug: "demo", Totals: totals}}}
	if diff := cmp.Diff(wantSummary, summary); diff != "" {
		t.Errorf("Summary.View() (-want +got):\n%s", diff)
	}
	if unset := wiretest.Unset(summary); len(unset) != 0 {
		t.Errorf("Summary.View() leaves %v unset", unset)
	}

	reader := views.Reader{Handle: "bob", Name: "Bob", FirstAt: from, LastAt: to, Views: 1}
	report := (&views.Report{Slug: "demo", From: from, To: to, Days: days, Totals: totals, UniqueVisitors: new(int64(2)), Previous: &before,
		Files:     []views.FileViews{{Path: "index.html", Views: 3}},
		Links:     []views.LinkViews{{Prefix: "ab2cd3ef", Label: "Acme", Views: 2, Visitors: 1, First: from, Last: from.AddDate(0, 0, 1)}},
		Versions:  []views.VersionViews{{Version: 2, Views: 3}},
		Referrers: []views.ReferrerViews{{Host: "example.org", Views: 1}},
		Readers:   []views.Reader{reader}}).View()
	wantReport := views.ReportView{Slug: "demo", From: "2026-10-01", To: "2026-10-02", Days: wantDays, Totals: totals, UniqueVisitors: new(int64(2)), Previous: &before,
		Files:     []views.FileViews{{Path: "index.html", Views: 3}},
		Links:     []views.LinkView{{Prefix: "ab2cd3ef", Label: "Acme", Views: 2, Visitors: 1, FirstDay: "2026-10-01", LastDay: "2026-10-02"}},
		Versions:  []views.VersionViews{{Version: 2, Views: 3}},
		Referrers: []views.ReferrerViews{{Host: "example.org", Views: 1}},
		Readers:   []views.Reader{reader}}
	if diff := cmp.Diff(wantReport, report); diff != "" {
		t.Errorf("Report.View() (-want +got):\n%s", diff)
	}
	// A page's days have no instance-wide count.
	if unset := wiretest.Unset(report, "InstanceVisitors"); len(unset) != 0 {
		t.Errorf("Report.View() leaves %v unset", unset)
	}

	empty := (&views.Report{From: from, To: to}).View()
	if empty.Days == nil || empty.Files == nil || empty.Links == nil || empty.Versions == nil || empty.Referrers == nil ||
		(&views.Summary{From: from, To: to}).View().Top == nil {
		t.Errorf("Report.View() of no views = %+v, want empty lists, not null", empty)
	}
	for _, tt := range []struct {
		name    string
		readers []views.Reader
		want    bool
	}{
		{"withheld", nil, false},
		{"none yet", []views.Reader{}, true},
	} {
		js, err := json.Marshal((&views.Report{From: from, To: to, Readers: tt.readers}).View())
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(js), `"readers":`); got != tt.want {
			t.Errorf("Report.View() with readers %s = %s; want readers shown %v", tt.name, js, tt.want)
		}
	}
}
