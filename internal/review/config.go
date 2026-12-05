package review

import (
	"errors"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

const (
	DefaultMaxOpenThreads      = 500
	DefaultMaxComments         = 100
	DefaultMaxBody             = 4096
	DefaultGuestCommentsPerDay = 200
	DefaultClaimTTL            = 30 * time.Minute
)

// Config is the review: section of the configuration.
type Config struct {
	// Off removes the comment layer, routes, tools and events: every method answers ErrDisabled.
	Enabled bool `yaml:"enabled"`
	// Per artifact; resolved threads do not count.
	MaxOpenThreads int `yaml:"max_open_threads"`
	// Per thread.
	MaxComments int         `yaml:"max_comments"`
	MaxBody     units.Bytes `yaml:"max_body"`
	// Per share link.
	GuestCommentsPerDay int `yaml:"guest_comments_per_day"`
	// How long claiming a thread keeps it from other credentials.
	ClaimTTL units.Duration `yaml:"claim_ttl"`
}

func DefaultConfig() Config {
	return Config{
		Enabled:             true,
		MaxOpenThreads:      DefaultMaxOpenThreads,
		MaxComments:         DefaultMaxComments,
		MaxBody:             DefaultMaxBody,
		GuestCommentsPerDay: DefaultGuestCommentsPerDay,
		ClaimTTL:            units.Duration(DefaultClaimTTL),
	}
}

// WithDefaults fills the limits left at zero; Enabled is kept as it is.
func (c Config) WithDefaults() Config {
	d := DefaultConfig()
	if c.MaxOpenThreads <= 0 {
		c.MaxOpenThreads = d.MaxOpenThreads
	}
	if c.MaxComments <= 0 {
		c.MaxComments = d.MaxComments
	}
	if c.MaxBody <= 0 {
		c.MaxBody = d.MaxBody
	}
	if c.GuestCommentsPerDay <= 0 {
		c.GuestCommentsPerDay = d.GuestCommentsPerDay
	}
	if c.ClaimTTL <= 0 {
		c.ClaimTTL = d.ClaimTTL
	}
	return c
}

// Validate returns every problem joined, each prefixed by its full key.
func (c Config) Validate() error {
	var errs []error
	for _, f := range []struct {
		key string
		n   int64
	}{
		{"max_open_threads", int64(c.MaxOpenThreads)},
		{"max_comments", int64(c.MaxComments)},
		{"max_body", int64(c.MaxBody)},
		{"guest_comments_per_day", int64(c.GuestCommentsPerDay)},
		{"claim_ttl", int64(c.ClaimTTL)},
	} {
		if f.n <= 0 {
			errs = append(errs, fmt.Errorf("review.%s: must be greater than 0", f.key))
		}
	}
	return errors.Join(errs...)
}
