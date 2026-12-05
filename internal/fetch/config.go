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

// URLs the server fetches for members: a file named by url in a create or
// update, and the page an import_page call copies. Public addresses only.
type Config struct {
	// false removes import_page and refuses files[].url.
	Enabled bool `yaml:"enabled"`
	// One request.
	Timeout units.Duration `yaml:"timeout"`
	// One import in all: its requests and parsing the page.
	Budget units.Duration `yaml:"budget"`
}

// Enabled is the caller's to act on: off, it makes no Client.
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
