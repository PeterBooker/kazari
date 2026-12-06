package views_test

import (
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/views"
)

func TestChart(t *testing.T) {
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	c := views.Chart([]views.DayTotals{
		{Day: day, Totals: views.Totals{Views: 4, Visitors: 2}},
		{Day: day.AddDate(0, 0, 1)},
		{Day: day.AddDate(0, 0, 2), Totals: views.Totals{Views: 1, Visitors: 1}},
	})
	if len(c.Bars) != 3 || c.Bars[1].Path != "" || c.Bars[0].Path == "" {
		t.Fatalf("Chart: bars %+v, want three, the middle one empty", c.Bars)
	}
	if want := "20 Nov: 4 views, 2 visitors"; c.Bars[0].Title != want {
		t.Errorf("Title = %q, want %q", c.Bars[0].Title, want)
	}
	if want := "Views a day from 20 Nov 2026 to 22 Nov 2026: 5 views in all, at most 4 views on one day."; c.Label != want {
		t.Errorf("Label = %q, want %q", c.Label, want)
	}
	if c.First != "20 Nov 2026" || c.Last != "22 Nov 2026" {
		t.Errorf("axis = %q to %q, want 20 Nov 2026 to 22 Nov 2026", c.First, c.Last)
	}
	if got := views.Chart(nil); len(got.Bars) != 0 {
		t.Errorf("Chart(nil) = %+v, want no bars", got)
	}
}
