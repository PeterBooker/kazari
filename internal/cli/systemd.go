package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/PeterBooker/kazari/deploy"
)

// Systemd is the service manager kazari init installs the unit into.
type Systemd struct {
	// The host's filesystem root, "/": the unit directories, the unit's search path and
	// the configuration the unit reads are under it.
	Root string
	// Whether this process may install and start a unit.
	Privileged bool
	// This binary, with symbolic links resolved.
	Executable string
	Systemctl  func(ctx context.Context, args ...string) error
}

const unitName = "kazari.service"

// unitDirs are where a unit may be installed, a package's included; init writes into the first.
var unitDirs = []string{"/etc/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"}

// systemd's search path for an ExecStart= command that is not a path, when ExecSearchPath= is not set.
var defaultSearchPath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin"}

func (sd *Systemd) path(p string) string { return filepath.Join(sd.Root, p) }

func (sd *Systemd) configPath() string { return sd.path(DefaultConfigPath) }

// installedUnit is the host path of the unit systemd loads for kazari, "" when none is installed.
func (sd *Systemd) installedUnit() string {
	for _, dir := range unitDirs {
		if p := sd.path(filepath.Join(dir, unitName)); fileExists(p) {
			return p
		}
	}
	return ""
}

// unitBinary is the kazari a unit starts, found as systemd finds it, or "" when no
// directory of the search path holds it.
func (sd *Systemd) unitBinary(unit []byte) (bin string, search []string) {
	var command string
	for line := range strings.Lines(string(unit)) {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "ExecSearchPath="); ok {
			search = strings.Split(v, ":")
		}
		if v, ok := strings.CutPrefix(line, "ExecStart="); ok && command == "" {
			if f := strings.Fields(strings.TrimLeft(v, "-@:+!|")); len(f) > 0 {
				command = f[0]
			}
		}
	}
	if search == nil {
		search = defaultSearchPath
	}
	if strings.Contains(command, "/") {
		return command, nil
	}
	for _, dir := range search {
		if p := filepath.Join(dir, command); fileExists(sd.path(p)) {
			return p, search
		}
	}
	return "", search
}

// canInstall says why init cannot install and start the service, or nil.
func canInstall(sd *Systemd, path string) error {
	switch {
	case sd == nil:
		return errors.New("systemd does not manage this host")
	case !sd.Privileged:
		return errors.New("installing the service needs root: sudo kazari init")
	case path != sd.configPath():
		return fmt.Errorf("the unit reads %s, not %s", sd.configPath(), path)
	case sd.Executable == "":
		return errors.New("cannot tell where this binary is, to check that the unit starts it")
	}
	unit := deploy.Unit
	if p := sd.installedUnit(); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		unit = b
	}
	// A unit that cannot find this binary fails with status 203/EXEC however often it restarts.
	bin, search := sd.unitBinary(unit)
	switch {
	case bin == "":
		return fmt.Errorf("the unit starts kazari from %s, and none of them holds it; install this binary there first: sudo install -m 0755 %s %s",
			strings.Join(search, " or "), sd.Executable, filepath.Join(search[0], "kazari"))
	case resolved(sd.path(bin)) != resolved(sd.Executable):
		return fmt.Errorf("the unit would start %s, not %s, which runs this command; run %s init instead, or install this binary as %s",
			bin, sd.Executable, bin, bin)
	}
	return nil
}

func resolved(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	return path
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// installUnit enables the service, and starts or restarts it when start is set; a
// package's unit is used as it is.
func installUnit(r *runner, sd *Systemd, start bool) error {
	unit := sd.installedUnit()
	if unit == "" {
		unit = sd.path(filepath.Join(unitDirs[0], unitName))
		if err := writeFileAtomic(unit, deploy.Unit, 0o644); err != nil {
			return fmt.Errorf("init: install the unit: %w", err)
		}
		fmt.Fprintf(r.Stdout, "\nwrote %s\n", unit)
	}
	calls := [][]string{{"daemon-reload"}, {"enable", unitName}}
	if start {
		calls = append(calls, []string{"restart", unitName})
	}
	for _, args := range calls {
		if err := sd.Systemctl(r.Ctx, args...); err != nil {
			return fmt.Errorf("init: %w", err)
		}
	}
	if start {
		fmt.Fprintf(r.Stdout, "started the service from %s; its log: journalctl -u kazari -f\n", unit)
	} else {
		fmt.Fprintf(r.Stdout, "enabled the service from %s, without starting it while a check fails\n", unit)
	}
	return nil
}
