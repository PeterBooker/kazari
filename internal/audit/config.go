package audit

import (
	"errors"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

const (
	// DefaultRetention is a year of events.
	DefaultRetention = 365 * 24 * time.Hour
	MinRetention     = 24 * time.Hour
)

// The audit log: who did what, which the dashboard shows as Activity.
type Config struct {
	// How long events are kept, at least 24h; 0 keeps them for good.
	Retention units.Duration `yaml:"retention"`
}

func DefaultConfig() Config {
	return Config{Retention: units.Duration(DefaultRetention)}
}

// Validate returns the problem keyed by its full path.
func (c Config) Validate() error {
	if r := c.Retention.Std(); r != 0 && r < MinRetention {
		return errors.New("audit.retention: must be 0, to keep every event, or at least " + units.Duration(MinRetention).String())
	}
	return nil
}
