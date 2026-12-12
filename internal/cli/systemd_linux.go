package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// HostSystemd returns nil unless systemd manages this host, as sd_booted decides.
func HostSystemd() *Systemd {
	if info, err := os.Stat("/run/systemd/system"); err != nil || !info.IsDir() {
		return nil
	}
	return &Systemd{
		UnitDirs:   []string{"/etc/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"},
		ConfigPath: DefaultConfigPath,
		Root:       os.Geteuid() == 0,
		Systemctl:  runSystemctl,
	}
}

func runSystemctl(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
	}
	return nil
}
