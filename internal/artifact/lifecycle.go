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

// Lifecycle is the lifecycle: section of the configuration. The intervals are
// the caller's, who runs Sweep and CollectGarbage on them.
type Lifecycle struct {
	// DefaultGrace is MarkStale's grace when the caller gives none.
	DefaultGrace units.Duration `yaml:"default_grace"`
	// Retention runs from soft delete to purge, Tombstone from purge to the slug being free again.
	Retention     units.Duration `yaml:"retention"`
	Tombstone     units.Duration `yaml:"tombstone"`
	SweepInterval units.Duration `yaml:"sweep_interval"`
	GCInterval    units.Duration `yaml:"gc_interval"`
	// KeepVersions counts newest versions kept besides the published and newer staged ones;
	// an artifact's kazari.keep_versions overrides it, 0 keeps all.
	KeepVersions int `yaml:"keep_versions"`
}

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
