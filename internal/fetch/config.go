package fetch

import (
	"errors"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

const (
	DefaultTimeout = 15 * time.Second
	DefaultBudget  = time.Minute
)

// Config is the fetch: section of the configuration. Enabled is the caller's
// to act on: off, it makes no Client, so import_page is gone and files[].url refused.
type Config struct {
	Enabled bool `yaml:"enabled"`
	// Timeout bounds one request, Budget one whole import.
	Timeout units.Duration `yaml:"timeout"`
	Budget  units.Duration `yaml:"budget"`
}

func DefaultConfig() Config {
	return Config{Enabled: true, Timeout: units.Duration(DefaultTimeout), Budget: units.Duration(DefaultBudget)}
}

// Validate returns every problem joined, each prefixed by its full key.
func (c Config) Validate() error {
	var errs []error
	if c.Timeout <= 0 {
		errs = append(errs, errors.New("fetch.timeout: must be greater than 0"))
	}
	if c.Budget <= 0 {
		errs = append(errs, errors.New("fetch.budget: must be greater than 0"))
	}
	if c.Budget < c.Timeout {
		errs = append(errs, errors.New("fetch.budget: must not be shorter than fetch.timeout"))
	}
	return errors.Join(errs...)
}
