package theme

import "testing"

func TestNewChart(t *testing.T) {
	c := NewChart([]Bar{{Value: 4, Title: "a"}, {}, {Value: 1, Title: "c"}}, "label", "first", "last")
	if c.Width != 3*chartSlot || c.Height != chartHeight || c.Label != "label" || c.First != "first" || c.Last != "last" {
		t.Errorf("NewChart = %dx%d %q %q %q, want %dx%d and the labels", c.Width, c.Height, c.Label, c.First, c.Last, 3*chartSlot, chartHeight)
	}
	if want := "M1,80V2Q1,0 3,0H9Q11,0 11,2V80Z"; c.Bars[0].Path != want {
		t.Errorf("the peak's bar = %q, want %q", c.Bars[0].Path, want)
	}
	if c.Bars[1].Path != "" {
		t.Errorf("a bar without a value = %q, want none", c.Bars[1].Path)
	}
	if want := "M25,80V62Q25,60 27,60H33Q35,60 35,62V80Z"; c.Bars[2].Path != want {
		t.Errorf("a quarter of the peak = %q, want %q", c.Bars[2].Path, want)
	}
	if c.Bars[2].X != 2*chartSlot || c.Bars[0].Title != "a" {
		t.Errorf("the bars' slots and titles = %+v", c.Bars)
	}
	if got, want := NewChart([]Bar{{Value: 1000}, {Value: 1}}, "", "", "").Bars[1].Path, "M13,80V79Q13,78 14,78H22Q23,78 23,79V80Z"; got != want {
		t.Errorf("a bar of a thousandth of the peak = %q, want %q: no flatter than its rounded top", got, want)
	}
}
