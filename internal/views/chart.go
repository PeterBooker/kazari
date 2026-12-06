package views

import (
	"fmt"
	"strconv"

	"github.com/PeterBooker/kazari/internal/theme"
)

const chartDay = "2 Jan 2006"

// Chart draws the days' views and daily visitors as two lines, for the pages that show them.
func Chart(days []DayTotals) theme.Chart {
	if len(days) == 0 {
		return theme.Chart{}
	}
	labels, titles := make([]string, len(days)), make([]string, len(days))
	views, visitors := make([]int64, len(days)), make([]int64, len(days))
	var peak, total int64
	for i, d := range days {
		labels[i] = d.Day.Format("2 Jan")
		titles[i] = d.Day.Format("Mon 2 Jan") + ": " + count(d.Views, "view") + ", " + count(d.Visitors, "visitor")
		views[i], visitors[i] = d.Views, d.Visitors
		peak = max(peak, d.Views)
		total += d.Views
	}
	from, to := days[0].Day.Format(chartDay), days[len(days)-1].Day.Format(chartDay)
	label := fmt.Sprintf("Views and daily visitors a day from %s to %s: %s in all, at most %s on one day.",
		from, to, count(total, "view"), count(peak, "view"))
	return theme.NewChart(label, labels, titles, theme.Series{Name: "Views", Values: views},
		theme.Series{Name: "Daily visitors", Values: visitors})
}

func count(n int64, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.FormatInt(n, 10) + " " + word + "s"
}
