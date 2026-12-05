package user

import (
	"errors"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

const (
	DefaultMinPasswordLength = 15
	DefaultInviteTTL         = 7 * 24 * time.Hour
	DefaultResetTTL          = 24 * time.Hour
	// LeastMinPasswordLength is the lowest LocalConfig.MinPasswordLength; the highest is MaxPasswordLength.
	LeastMinPasswordLength = 8
)

// LocalConfig is the auth.local: section of the configuration: built-in accounts.
type LocalConfig struct {
	// Nil follows auth.oidc: on without a provider, off with one.
	Enabled           *bool          `yaml:"enabled"`
	MinPasswordLength int            `yaml:"min_password_length"`
	InviteTTL         units.Duration `yaml:"invite_ttl"`
	ResetTTL          units.Duration `yaml:"reset_ttl"`
}

func DefaultLocalConfig() LocalConfig {
	return LocalConfig{
		MinPasswordLength: DefaultMinPasswordLength,
		InviteTTL:         units.Duration(DefaultInviteTTL),
		ResetTTL:          units.Duration(DefaultResetTTL),
	}
}

// On resolves Enabled; idp says whether an identity provider is configured.
func (c LocalConfig) On(idp bool) bool {
	if c.Enabled != nil {
		return *c.Enabled
	}
	return !idp
}

// Validate returns every problem joined, each prefixed by its full key. That
// Enabled agrees with auth.oidc is the caller's to check.
func (c LocalConfig) Validate() error {
	var errs []error
	if c.MinPasswordLength < LeastMinPasswordLength || c.MinPasswordLength > MaxPasswordLength {
		errs = append(errs, fmt.Errorf("auth.local.min_password_length: must be between %d and %d", LeastMinPasswordLength, MaxPasswordLength))
	}
	if c.InviteTTL <= 0 {
		errs = append(errs, errors.New("auth.local.invite_ttl: must be greater than 0"))
	}
	if c.ResetTTL <= 0 {
		errs = append(errs, errors.New("auth.local.reset_ttl: must be greater than 0"))
	}
	return errors.Join(errs...)
}
