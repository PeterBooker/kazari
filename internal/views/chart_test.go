package views_test

import (
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/views"
)

func TestChart(t *testing.T) {
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	c := views.Chart([]views.DayTotals{
		{Day: day, Views: 4, Visitors: 2},
		{Day: day.AddDate(0, 0, 1)},
		{Day: day.AddDate(0, 0, 2), Views: 1, Visitors: 1},
	})
	if len(c.Spots) != 3 || len(c.Lines) != 2 || c.Lines[0].Name != "Views" || c.Lines[1].Name != "Daily visitors" {
		t.Fatalf("Chart: %d spots and lines %+v, want three spots and a line of views and one of daily visitors", len(c.Spots), c.Lines)
	}
	if want := "Fri 20 Nov: 4 views, 2 visitors"; c.Spots[0].Title != want {
		t.Errorf("Title = %q, want %q", c.Spots[0].Title, want)
	}
	if want := "Views and daily visitors a day from 20 Nov 2026 to 22 Nov 2026: 5 views in all, at most 4 views on one day."; c.Label != want {
		t.Errorf("Label = %q, want %q", c.Label, want)
	}
	if c.XTicks[0].Text != "20 Nov" || c.XTicks[len(c.XTicks)-1].Text != "22 Nov" {
		t.Errorf("date axis = %+v, want 20 Nov to 22 Nov", c.XTicks)
	}
	if got := views.Chart(nil); len(got.Spots) != 0 {
		t.Errorf("Chart(nil) = %+v, want no spots", got)
	}
}
