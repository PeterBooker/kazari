package theme

import (
	"math"
	"strconv"
	"strings"
)

// Chart geometry in viewBox units: the box, the plot inside it with room for the axes' labels, and how
// many gaps the value axis and the most the date axis are cut into.
const (
	chartWidth   = 720
	chartHeight  = 240
	chartLeft    = 44
	chartRight   = 712
	chartTop     = 10
	chartBottom  = 212
	chartYTicks  = 4
	chartXLabels = 6
	// chartLabelRoom is the space a date's label takes on the axis, with a gap.
	chartLabelRoom = 80
)

// Series is one line of a chart, a value for each of its points; at most two are told apart.
type Series struct {
	Name   string
	Values []int64
}

// Tick is a labelled place on an axis, Pos along it in viewBox units.
type Tick struct {
	Pos  float64
	Text string
	// Anchor is where the text hangs from Pos: start, middle or end.
	Anchor string
}

// Line is a series drawn: Path the line through its points, Area the same closed down to the base.
type Line struct {
	Name, Class string
	Path, Area  string
}

// Spot is a point on the date axis: the column from Left, Width wide, takes the pointer and reads Title.
type Spot struct {
	X, Left, Width float64
	Title          string
	Dots           []Dot
}

type Dot struct {
	Y     float64
	Class string
}

// Chart is what "theme/chart" draws. Label describes it to a screen reader, which reads no axis.
type Chart struct {
	Width, Height            int
	Left, Right, Top, Bottom float64
	Label                    string
	YTicks, XTicks           []Tick
	Lines                    []Line
	Spots                    []Spot
	// Legend names the lines when there is more than one.
	Legend bool
}

func (c Chart) PlotHeight() float64 { return c.Bottom - c.Top }

// NewChart draws a line for each series over the points that labels name on the date axis and titles
// describe on hover. The value axis runs from 0 to a round number at or above the highest value.
func NewChart(label string, labels, titles []string, series ...Series) Chart {
	c := Chart{Width: chartWidth, Height: chartHeight, Left: chartLeft, Right: chartRight, Top: chartTop, Bottom: chartBottom,
		Label: label, Legend: len(series) > 1}
	n := len(labels)
	if n == 0 {
		return c
	}
	var peak int64
	for _, s := range series {
		for _, v := range s.Values {
			peak = max(peak, v)
		}
	}
	step := niceStep(peak)
	top := step * chartYTicks
	y := func(v int64) float64 { return chartBottom - float64(v)/float64(top)*(chartBottom-chartTop) }
	for i := range chartYTicks + 1 {
		v := step * int64(i)
		c.YTicks = append(c.YTicks, Tick{Pos: y(v), Text: strconv.FormatInt(v, 10), Anchor: "end"})
	}

	gap := float64(chartRight-chartLeft) / float64(max(n-1, 1))
	x := func(i int) float64 {
		if n == 1 {
			return (chartLeft + chartRight) / 2
		}
		return chartLeft + float64(i)*gap
	}
	every := max(1, int(math.Ceil(float64(n-1)/float64(chartXLabels-1))))
	for i := n - 1; i >= 0; i -= every {
		anchor := "middle"
		switch {
		case n > 1 && i == n-1:
			anchor = "end"
		case n > 1 && i == 0:
			anchor = "start"
		}
		c.XTicks = append([]Tick{{Pos: x(i), Text: labels[i], Anchor: anchor}}, c.XTicks...)
	}
	// The first day is labelled too where its label has room before the next.
	if first := c.XTicks[0]; first.Pos-chartLeft >= chartLabelRoom {
		c.XTicks = append([]Tick{{Pos: chartLeft, Text: labels[0], Anchor: "start"}}, c.XTicks...)
	}

	for k, s := range series {
		class := "chart-series-" + strconv.Itoa(min(k, 1)+1)
		var path strings.Builder
		for i := range n {
			cmd := "L"
			if i == 0 {
				cmd = "M"
			}
			path.WriteString(cmd + num(x(i)) + "," + num(y(valueAt(s.Values, i))))
		}
		line := Line{Name: s.Name, Class: class, Path: path.String()}
		if k == 0 {
			line.Area = line.Path + "L" + num(x(n-1)) + "," + num(chartBottom) + "L" + num(x(0)) + "," + num(chartBottom) + "Z"
		}
		c.Lines = append(c.Lines, line)
	}

	for i := range n {
		left, right := x(i)-gap/2, x(i)+gap/2
		if n == 1 {
			left, right = chartLeft, chartRight
		}
		sp := Spot{X: x(i), Left: max(left, chartLeft), Title: valueAtString(titles, i)}
		sp.Width = min(right, chartRight) - sp.Left
		for k, s := range series {
			sp.Dots = append(sp.Dots, Dot{Y: y(valueAt(s.Values, i)), Class: "chart-series-" + strconv.Itoa(min(k, 1)+1)})
		}
		c.Spots = append(c.Spots, sp)
	}
	return c
}

// niceStep is the smallest round gap between the value axis' ticks (a whole number among 1, 1.5, 2,
// 2.5, 3, 4, 5, 6 and 8 times a power of ten) of which chartYTicks reach peak.
func niceStep(peak int64) int64 {
	raw := float64(peak) / chartYTicks
	if raw <= 1 {
		return 1
	}
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	for _, m := range []float64{1, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10} {
		if step := m * mag; step >= raw && step == math.Trunc(step) {
			return int64(step)
		}
	}
	return int64(10 * mag)
}

func valueAt(vs []int64, i int) int64 {
	if i < len(vs) {
		return vs[i]
	}
	return 0
}

func valueAtString(vs []string, i int) string {
	if i < len(vs) {
		return vs[i]
	}
	return ""
}

func num(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }
