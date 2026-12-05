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

// Built-in accounts: a password per person, set through an invite or reset
// link that an admin copies and sends. On when auth.oidc is absent, off when
// it is present; the two never run together.
type LocalConfig struct {
	// Unset follows auth.oidc: true without it, false with it.
	Enabled *bool `yaml:"enabled"`
	// 8 to 256.
	MinPasswordLength int `yaml:"min_password_length"`
	// How long an invite link works.
	InviteTTL units.Duration `yaml:"invite_ttl"`
	// How long a password reset link works.
	ResetTTL units.Duration `yaml:"reset_ttl"`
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
