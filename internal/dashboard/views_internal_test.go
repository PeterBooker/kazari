package dashboard

import (
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/views"
)

func TestTrend(t *testing.T) {
	tests := []struct {
		now, before int64
		want        string
	}{
		{0, 0, "none in the week before either"},
		{3, 0, "none in the week before"},
		{4, 4, "the same as the week before"},
		{6, 4, "up 50% on the week before"},
		{1, 4, "down 75% on the week before"},
		{1000, 1001, "about the same as the week before"},
	}
	for _, tt := range tests {
		if got := trend(tt.now, tt.before); got != tt.want {
			t.Errorf("trend(%d, %d) = %q, want %q", tt.now, tt.before, got, tt.want)
		}
	}
}

func TestViewChart(t *testing.T) {
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	c := newViewChart([]views.DayTotals{
		{Day: day, Totals: views.Totals{Views: 4, Visitors: 2}},
		{Day: day.AddDate(0, 0, 1)},
		{Day: day.AddDate(0, 0, 2), Totals: views.Totals{Views: 1, Visitors: 1}},
	})
	if len(c.Bars) != 3 || len(c.Days) != 3 {
		t.Fatalf("newViewChart: %d bars for %d days, want 3 of each", len(c.Bars), len(c.Days))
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
}
