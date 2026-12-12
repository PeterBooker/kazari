package backup

import (
	"errors"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

// DefaultMaxAge suits a backup taken every night, with a day to spare for one that failed.
const DefaultMaxAge = 48 * time.Hour

// Backups of the instance: how old the newest may be before kazari admin ready warns.
type Config struct {
	// How long after the last backup kazari admin ready warns that none is
	// newer; 0 turns the check off.
	MaxAge units.Duration `yaml:"max_age"`
}

func DefaultConfig() Config {
	return Config{MaxAge: units.Duration(DefaultMaxAge)}
}

// Validate returns the problem keyed by its full path.
func (c Config) Validate() error {
	if c.MaxAge < 0 {
		return errors.New("backup.max_age: must be 0, to turn the check off, or longer")
	}
	return nil
}
