package backup

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

const (
	// DefaultMaxAge suits a backup taken every night, with a day to spare for one that failed.
	DefaultMaxAge = 48 * time.Hour
	// DefaultInterval is a backup a night: half of DefaultMaxAge, so one failed run does not trip the check.
	DefaultInterval = 24 * time.Hour
	// MinInterval: every run copies the whole database.
	MinInterval = time.Hour
	// DefaultKeep is a week of nightly restore points.
	DefaultKeep = 7
)

// Backups of the instance: how old the newest may be before kazari admin ready
// warns, and the backups the server takes itself.
type Config struct {
	// How long after the last backup kazari admin ready warns that none is
	// newer; 0 turns the check off.
	MaxAge units.Duration `yaml:"max_age"`
	// An absolute path outside data_dir where the server writes a backup every
	// interval, each a directory named kazari-<UTC time> that kazari admin
	// restore-backup takes as it is; "" leaves backups to you.
	Dir string `yaml:"dir"`
	// How often the server writes a backup into dir; at least 1h, and shorter
	// than max_age when that is set.
	Interval units.Duration `yaml:"interval"`
	// How many of the backups in dir to keep; older ones are removed once a new
	// one is complete.
	Keep int `yaml:"keep"`
}

func DefaultConfig() Config {
	return Config{MaxAge: units.Duration(DefaultMaxAge), Interval: units.Duration(DefaultInterval), Keep: DefaultKeep}
}

func (c Config) Validate() error {
	if c.MaxAge < 0 {
		return errors.New("backup.max_age: must not be negative; 0 turns the check off")
	}
	if c.Dir == "" {
		return nil
	}
	if !filepath.IsAbs(c.Dir) {
		return fmt.Errorf("backup.dir: %q is not an absolute path", c.Dir)
	}
	if c.Interval.Std() < MinInterval {
		return fmt.Errorf("backup.interval: %s is shorter than %s", c.Interval, units.Duration(MinInterval))
	}
	if c.MaxAge > 0 && c.Interval >= c.MaxAge {
		return fmt.Errorf("backup.interval: %s is not shorter than backup.max_age (%s), so kazari admin ready would warn before every backup; shorten the interval or raise max_age", c.Interval, c.MaxAge)
	}
	if c.Keep < 1 {
		return fmt.Errorf("backup.keep: %d must be at least 1", c.Keep)
	}
	return nil
}

// CheckDir fails when dir lies in dataDir: the backups would be lost with the
// data they are for, and a copy of the data directory would hold them all.
func (c Config) CheckDir(dataDir string) error {
	if c.Dir == "" {
		return nil
	}
	data, err := filepath.Abs(dataDir)
	if err != nil {
		return fmt.Errorf("backup.dir: %w", err)
	}
	if rel, err := filepath.Rel(data, filepath.Clean(c.Dir)); err == nil && filepath.IsLocal(rel) {
		return fmt.Errorf("backup.dir: %s is inside data_dir (%s); choose a directory outside it, ideally on another disk", c.Dir, dataDir)
	}
	return nil
}
