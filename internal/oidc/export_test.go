package oidc

import "time"

func WithTimeout(cfg Config, d time.Duration) Config {
	cfg.timeout = d
	return cfg
}
