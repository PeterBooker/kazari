package views

import (
	"errors"
	"strconv"
	"time"
	// analytics.timezone loads on a host without a zone database, such as the container image.
	_ "time/tzdata"

	"github.com/PeterBooker/kazari/internal/units"
)

const MinRetention = 24 * time.Hour

// The values of Config.VisitorWindow.
const (
	WindowDay   = "day"
	WindowMonth = "month"
)

// Page views of artifacts, counted in memory and stored as daily totals for
// the dashboard; no request log, IP address or user agent is kept.
type Config struct {
	// false counts nothing.
	Enabled bool `yaml:"enabled"`
	// Record which members opened a members page.
	Readers bool `yaml:"readers"`
	// Keep the host of the page a view came from, when the browser sends one.
	Referrers bool `yaml:"referrers"`
	// How long daily counts are kept, at least 24h; reports reach back 366 days at most.
	Retention units.Duration `yaml:"retention"`
	// The IANA time zone whose midnight starts a day, such as Europe/Oslo. Set it once: days
	// already counted keep the zone they were counted in.
	Timezone string `yaml:"timezone"`
	// How long a visitor is told apart from the others, day or month. The key that hashes visitors is
	// stored for that long and then replaced: with day a visitor cannot be followed from one day to the
	// next; with month reports also count each visitor once a calendar month, and a visitor can be told
	// apart until the month ends.
	VisitorWindow string `yaml:"visitor_window"`
}

// Enabled is the caller's to act on: off, it makes no Service or Recorder.
func DefaultConfig() Config {
	return Config{Enabled: true, Readers: true, Retention: units.Duration(MaxDays * 24 * time.Hour), Timezone: "UTC", VisitorWindow: WindowDay}
}

// Validate returns the problem keyed by its full path.
func (c Config) Validate() error {
	if c.Retention.Std() < MinRetention {
		return errors.New("analytics.retention: must be at least " + units.Duration(MinRetention).String())
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil || c.Timezone == "Local" {
		return errors.New("analytics.timezone: " + strconv.Quote(c.Timezone) + " is not an IANA time zone, such as UTC or Europe/Oslo")
	}
	if c.VisitorWindow != WindowDay && c.VisitorWindow != WindowMonth {
		return errors.New("analytics.visitor_window: " + strconv.Quote(c.VisitorWindow) + " is not " + WindowDay + " or " + WindowMonth)
	}
	return nil
}

// Period is the first instant of the window t falls in: its day, or the first day of its month.
func (c Config) Period(t time.Time, loc *time.Location) time.Time {
	if c.VisitorWindow != WindowMonth {
		return Day(t, loc)
	}
	y, m, _ := t.In(loc).Date()
	return Day(time.Date(y, m, 1, 12, 0, 0, 0, loc), loc)
}

// Location is Timezone's, UTC when it names none.
func (c Config) Location() *time.Location {
	if loc, err := time.LoadLocation(c.Timezone); err == nil && c.Timezone != "Local" {
		return loc
	}
	return time.UTC
}
