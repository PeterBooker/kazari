package views_test

import (
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/views"
)

func TestConfigValidate(t *testing.T) {
	ok := views.DefaultConfig()
	tests := []struct {
		name string
		edit func(c *views.Config)
		ok   bool
	}{
		{"default", func(*views.Config) {}, true},
		{"a zone", func(c *views.Config) { c.Timezone = "Europe/Oslo" }, true},
		{"no zone", func(c *views.Config) { c.Timezone = "" }, true},
		{"an unknown zone", func(c *views.Config) { c.Timezone = "Mars/Olympus" }, false},
		{"the host's zone", func(c *views.Config) { c.Timezone = "Local" }, false},
		{"a short retention", func(c *views.Config) { c.Retention = units.Duration(time.Hour) }, false},
	}
	for _, tt := range tests {
		c := ok
		tt.edit(&c)
		if err := c.Validate(); (err == nil) != tt.ok {
			t.Errorf("%s: Validate(%+v) = %v, want ok %v", tt.name, c, err, tt.ok)
		}
	}
}

func TestDay(t *testing.T) {
	oslo, err := time.LoadLocation("Europe/Oslo")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		at   time.Time
		loc  *time.Location
		want time.Time
	}{
		{"utc", time.Date(2026, 10, 24, 23, 30, 0, 0, time.UTC), time.UTC, time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)},
		{"after midnight in oslo", time.Date(2026, 10, 24, 22, 30, 0, 0, time.UTC), oslo, time.Date(2026, 10, 25, 0, 0, 0, 0, oslo)},
		{"the day the clocks go back", time.Date(2026, 10, 25, 22, 59, 0, 0, time.UTC), oslo, time.Date(2026, 10, 25, 0, 0, 0, 0, oslo)},
		{"the day after", time.Date(2026, 10, 25, 23, 0, 0, 0, time.UTC), oslo, time.Date(2026, 10, 26, 0, 0, 0, 0, oslo)},
	}
	for _, tt := range tests {
		if got := views.Day(tt.at, tt.loc); !got.Equal(tt.want) {
			t.Errorf("%s: Day(%v, %v) = %v, want %v", tt.name, tt.at, tt.loc, got, tt.want)
		}
	}
}

// Every day of a year is one date, in zones where the clocks change at midnight too, so no day repeats or is lost.
func TestDaysAcrossAYear(t *testing.T) {
	for _, zone := range []string{"UTC", "Europe/Oslo", "America/Santiago", "Africa/Cairo", "Asia/Beirut", "America/Havana", "Atlantic/Azores"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		d := views.Day(time.Date(2026, 1, 1, 12, 0, 0, 0, loc), loc)
		want := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		for range 400 {
			if y, m, dd := d.Date(); y != want.Year() || m != want.Month() || dd != want.Day() {
				t.Fatalf("%s: day %v, want %s", zone, d, want.Format(time.DateOnly))
			}
			if again := views.Day(d, loc); !again.Equal(d) {
				t.Fatalf("%s: Day(%v) = %v, want the day itself", zone, d, again)
			}
			if before := views.Day(d.Add(-time.Nanosecond), loc); before.Equal(d) {
				t.Fatalf("%s: %v is not the first instant of its day", zone, d)
			}
			d, want = views.AddDays(d, 1), want.AddDate(0, 0, 1)
		}
	}
}
