package views

import (
	"errors"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

const MinRetention = 24 * time.Hour

// Page views of artifacts, counted in memory and stored as daily totals for
// the dashboard; no request log, IP address or user agent is kept.
type Config struct {
	// false counts nothing.
	Enabled bool `yaml:"enabled"`
	// Record which members opened a members page.
	Readers bool `yaml:"readers"`
	// How long daily counts are kept, at least 24h; reports reach back 366 days at most.
	Retention units.Duration `yaml:"retention"`
}

// Enabled is the caller's to act on: off, it makes no Service or Recorder.
func DefaultConfig() Config {
	return Config{Enabled: true, Readers: true, Retention: units.Duration(MaxDays * 24 * time.Hour)}
}

// Validate returns the problem keyed by its full path.
func (c Config) Validate() error {
	if c.Retention.Std() < MinRetention {
		return errors.New("analytics.retention: must be at least " + units.Duration(MinRetention).String())
	}
	return nil
}
