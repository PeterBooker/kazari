package theme

import (
	"strconv"
	"strings"
)

// Chart geometry in viewBox units: a slot per bar, a bar inside it, a plot this high above the baseline.
const (
	chartSlot   = 12
	chartWidth  = 10
	chartHeight = 80
	chartRadius = 2
)

// Bar is one slot of a bar chart; Title is read on hover and by a screen reader.
type Bar struct {
	Value int64
	Title string
}

// ChartBar is a Bar placed: X is the left of its slot, which takes the pointer; Path is empty for no value.
type ChartBar struct {
	X     int
	Path  string
	Title string
}

// Chart is what "theme/chart" draws: Label describes it to a screen reader, First and Last name the ends of its axis.
type Chart struct {
	Width, Height, Slot int
	Bars                []ChartBar
	Label, First, Last  string
}

// NewChart scales the bars to the tallest; a bar with a value never draws flatter than its rounded top.
func NewChart(bars []Bar, label, first, last string) Chart {
	c := Chart{Width: len(bars) * chartSlot, Height: chartHeight, Slot: chartSlot, Label: label, First: first, Last: last}
	var peak int64
	for _, b := range bars {
		peak = max(peak, b.Value)
	}
	for i, b := range bars {
		cb := ChartBar{X: i * chartSlot, Title: b.Title}
		if b.Value > 0 {
			h := max(float64(chartRadius), float64(b.Value)/float64(peak)*chartHeight)
			cb.Path = barPath(float64(i*chartSlot+(chartSlot-chartWidth)/2), chartHeight-h, chartWidth, h)
		}
		c.Bars = append(c.Bars, cb)
	}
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
