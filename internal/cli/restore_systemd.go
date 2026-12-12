package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// stateDir lets restore-backup restore onto a new host before the service has
// ever run. Under DynamicUser=, systemd keeps a StateDirectory= in
// /var/lib/private/ behind a symlink and gives it an owner that exists only while
// the service runs, or, with id-mapped mounts, nobody: a directory made by hand
// gets neither. A transient unit for the same user and state directory has systemd
// make it as the service would, and the restored files take its owner.
type stateDir struct {
	unit   string
	libDir string
	run    func(ctx context.Context, name string, args ...string) ([]byte, error)
}

var hostStateDir = stateDir{unit: "kazari.service", libDir: "/var/lib", run: runCommand}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return out, fmt.Errorf("%s: %w: %s", name, err, msg)
		}
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

// prepare has systemd create dataDir when it is the StateDirectory= of the unit,
// a DynamicUser= service, and does not exist yet; it reports whether it did. A host
// without systemd, or with another unit, needs nothing.
func (s stateDir) prepare(ctx context.Context, dataDir string) (bool, error) {
	if runtime.GOOS != "linux" {
		return false, nil
	}
	dataDir = filepath.Clean(dataDir)
	if !strings.HasPrefix(dataDir, s.libDir+string(filepath.Separator)) {
		return false, nil
	}
	if _, err := os.Lstat(dataDir); !errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	out, err := s.run(ctx, "systemctl", "show", s.unit, "--property=DynamicUser", "--property=StateDirectory", "--property=User")
	if err != nil {
		return false, nil //nolint:nilerr // no systemd, or none we can ask: a plain directory is what the server gets
	}
	props := map[string]string{}
	for line := range bytes.Lines(out) {
		if k, v, ok := strings.Cut(strings.TrimSpace(string(line)), "="); ok {
			props[k] = v
		}
	}
	if props["DynamicUser"] != "yes" {
		return false, nil
	}
	state := ""
	for d := range strings.FieldsSeq(props["StateDirectory"]) {
		if filepath.Join(s.libDir, d) == dataDir {
			state = d
		}
	}
	if state == "" {
		return false, nil
	}
	// The unit's user is named after it unless User= names another.
	user := cmp.Or(props["User"], strings.TrimSuffix(s.unit, ".service"))
	_, err = s.run(ctx, "systemd-run", "--quiet", "--wait", "--collect",
		"--property=DynamicUser=yes", "--property=User="+user, "--property=StateDirectory="+state, "true")
	if err != nil {
		name := strings.TrimSuffix(s.unit, ".service")
		return false, fmt.Errorf("systemd did not create %s for %s: %w; start and stop the service once "+
			"(sudo systemctl start %s, then sudo systemctl stop %s) and run the restore again", dataDir, s.unit, err, name, name)
	}
	return true, nil
}
