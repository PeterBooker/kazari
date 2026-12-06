package theme

import (
	"slices"
	"testing"
)

func TestNewChart(t *testing.T) {
	c := NewChart("label", []string{"1 Nov", "2 Nov", "3 Nov"}, []string{"a", "b", "c"},
		Series{Name: "Views", Values: []int64{4, 0, 9}}, Series{Name: "Visitors", Values: []int64{2, 0, 3}})
	var yTexts []string
	for _, tk := range c.YTicks {
		yTexts = append(yTexts, tk.Text)
	}
	if want := []string{"0", "3", "6", "9", "12"}; !slices.Equal(yTexts, want) {
		t.Errorf("value axis = %v, want %v", yTexts, want)
	}
	if c.YTicks[0].Pos != chartBottom || c.YTicks[4].Pos != chartTop {
		t.Errorf("value axis runs from %v to %v, want from the base %d to the top %d", c.YTicks[0].Pos, c.YTicks[4].Pos, chartBottom, chartTop)
	}
	want := []Tick{{Pos: chartLeft, Text: "1 Nov", Anchor: "start"}, {Pos: 378, Text: "2 Nov", Anchor: "middle"}, {Pos: chartRight, Text: "3 Nov", Anchor: "end"}}
	if !slices.Equal(c.XTicks, want) {
		t.Errorf("date axis = %+v, want %+v", c.XTicks, want)
	}
	if len(c.Lines) != 2 || c.Lines[0].Class != "chart-series-1" || c.Lines[1].Class != "chart-series-2" || c.Lines[1].Area != "" {
		t.Fatalf("lines = %+v, want two, an area under the first alone", c.Lines)
	}
	if want := "M44,144.67L378,212L712,60.5"; c.Lines[0].Path != want {
		t.Errorf("the first line = %q, want %q", c.Lines[0].Path, want)
	}
	if want := "M44,144.67L378,212L712,60.5L712,212L44,212Z"; c.Lines[0].Area != want {
		t.Errorf("the area = %q, want %q", c.Lines[0].Area, want)
	}
	if len(c.Spots) != 3 || c.Spots[0].Left != chartLeft || c.Spots[2].Left+c.Spots[2].Width != chartRight ||
		len(c.Spots[1].Dots) != 2 || c.Spots[1].Title != "b" || c.Spots[1].Width != 334 {
		t.Errorf("spots = %+v, want a column for each point within the plot, with a dot for each line", c.Spots)
	}
	if !c.Legend || NewChart("", []string{"x"}, nil, Series{Values: []int64{1}}).Legend {
		t.Error("a legend goes with two lines alone")
	}
}

func TestNiceStep(t *testing.T) {
	for _, tt := range []struct{ peak, want int64 }{
		{0, 1}, {4, 1}, {5, 2}, {9, 3}, {12, 3}, {20, 5}, {21, 6}, {96, 25}, {140, 40}, {1000, 250}, {1201, 400},
	} {
		if got := niceStep(tt.peak); got != tt.want {
			t.Errorf("niceStep(%d) = %d, want %d", tt.peak, got, tt.want)
		}
	}
}

// A month's date axis has a few labels, the last of them today.
func TestDateAxis(t *testing.T) {
	labels := make([]string, 30)
	for i := range labels {
		labels[i] = string(rune('a' + i%26))
	}
	c := NewChart("", labels, nil, Series{Values: make([]int64, 30)})
	last := c.XTicks[len(c.XTicks)-1]
	if len(c.XTicks) > chartXLabels || last.Pos != chartRight || last.Text != labels[29] || c.XTicks[0].Text != labels[0] {
		t.Errorf("a month's date axis = %+v, want at most %d labels from the first day to today", c.XTicks, chartXLabels)
	}
	for i := 1; i < len(c.XTicks); i++ {
		if c.XTicks[i].Pos-c.XTicks[i-1].Pos < chartLabelRoom {
			t.Errorf("date labels %q and %q are %v apart, want at least %d", c.XTicks[i-1].Text, c.XTicks[i].Text,
				c.XTicks[i].Pos-c.XTicks[i-1].Pos, chartLabelRoom)
		}
	}
	if one := NewChart("", []string{"today"}, nil, Series{Values: []int64{3}}); len(one.Spots) != 1 || one.Spots[0].Width != chartRight-chartLeft {
		t.Errorf("a chart of one day = %+v, want its spot across the plot", one.Spots)
	}
}
