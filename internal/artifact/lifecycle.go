package artifact

import (
	"errors"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

const (
	DefaultGrace         = 14 * 24 * time.Hour
	DefaultRetention     = 30 * 24 * time.Hour
	DefaultTombstone     = 90 * 24 * time.Hour
	DefaultSweepInterval = 15 * time.Minute
	DefaultGCInterval    = time.Hour
	DefaultKeepVersions  = 25
	MaxKeepVersions      = 10000
)

// How long stale and deleted artifacts last, and how often the sweep and gc
// jobs that retire them run.
type Lifecycle struct {
	// The grace of a stale mark that names none.
	DefaultGrace units.Duration `yaml:"default_grace"`
	// From soft delete to purge.
	Retention units.Duration `yaml:"retention"`
	// From purge to the slug being free again.
	Tombstone units.Duration `yaml:"tombstone"`
	// How often the sweep job runs.
	SweepInterval units.Duration `yaml:"sweep_interval"`
	// How often the gc job runs.
	GCInterval units.Duration `yaml:"gc_interval"`
	// Newest versions of an artifact a new version leaves, besides the
	// published one and staged ones newer than it; kazari.keep_versions
	// metadata overrides it, 0 keeps every version.
	KeepVersions int `yaml:"keep_versions"`
}

// The intervals are the caller's, who runs Sweep and CollectGarbage on them.
func DefaultLifecycle() Lifecycle {
	return Lifecycle{
		DefaultGrace:  units.Duration(DefaultGrace),
		Retention:     units.Duration(DefaultRetention),
		Tombstone:     units.Duration(DefaultTombstone),
		SweepInterval: units.Duration(DefaultSweepInterval),
		GCInterval:    units.Duration(DefaultGCInterval),
		KeepVersions:  DefaultKeepVersions,
	}
}

// Validate returns every problem joined, each prefixed by its full key.
func (l Lifecycle) Validate() error {
	var errs []error
	for _, f := range []struct {
		key string
		d   units.Duration
	}{
		{"default_grace", l.DefaultGrace},
		{"retention", l.Retention},
		{"tombstone", l.Tombstone},
		{"sweep_interval", l.SweepInterval},
		{"gc_interval", l.GCInterval},
	} {
		if f.d <= 0 {
			errs = append(errs, fmt.Errorf("lifecycle.%s: must be greater than 0", f.key))
		}
	}
	if l.KeepVersions < 0 || l.KeepVersions > MaxKeepVersions {
		errs = append(errs, fmt.Errorf("lifecycle.keep_versions: must be a whole number from 0 (keep every version) to %d", MaxKeepVersions))
	}
	return errors.Join(errs...)
}
