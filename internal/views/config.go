package views

import (
	"errors"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

const MinRetention = 24 * time.Hour

// Config is the analytics: section of the configuration. Enabled is the
// caller's to act on: off, it makes no Service or Recorder.
type Config struct {
	Enabled bool `yaml:"enabled"`
	// Readers records which members opened a members page.
	Readers bool `yaml:"readers"`
	// Retention is how long daily counts are kept; reports reach back at most MaxDays.
	Retention units.Duration `yaml:"retention"`
}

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
