package cli

import "context"

// Systemd is the service manager kazari init installs the unit into.
type Systemd struct {
	// Where an installed kazari.service may be, a package's included; init writes one into the first.
	UnitDirs []string
	// The configuration file the unit reads.
	ConfigPath string
	// Whether this process may install and start a unit.
	Root bool
	// Runs systemctl with args.
	Systemctl func(ctx context.Context, args ...string) error
}
