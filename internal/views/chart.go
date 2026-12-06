package views

import (
	"fmt"
	"strconv"

	"github.com/PeterBooker/kazari/internal/theme"
)

const chartDay = "2 Jan 2006"

// Chart draws the days' views a bar each, for the pages that show them.
func Chart(days []DayTotals) theme.Chart {
	if len(days) == 0 {
		return theme.Chart{}
	}
	bars := make([]theme.Bar, len(days))
	var peak, total int64
	for i, d := range days {
		bars[i] = theme.Bar{Value: d.Views, Title: d.Day.Format("2 Jan") + ": " + count(d.Views, "view") + ", " + count(d.Visitors, "visitor")}
		peak = max(peak, d.Views)
		total += d.Views
	}
	from, to := days[0].Day.Format(chartDay), days[len(days)-1].Day.Format(chartDay)
	label := fmt.Sprintf("Views a day from %s to %s: %s in all, at most %s on one day.", from, to, count(total, "view"), count(peak, "view"))
	return theme.NewChart(bars, label, from, to)
}

func count(n int64, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.FormatInt(n, 10) + " " + word + "s"
}
