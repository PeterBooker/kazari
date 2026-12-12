package cli_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/cli"
)

func TestPrepareStateDir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd runs on Linux only")
	}
	const dynamic = "DynamicUser=yes\nStateDirectory=kazari\nUser=\n"
	made := []string{"systemd-run", "--quiet", "--wait", "--collect",
		"--property=DynamicUser=yes", "--property=User=kazari", "--property=StateDirectory=kazari", "true"}
	tests := []struct {
		name    string
		show    string
		showErr error
		runErr  error
		dir     string // under the test's /var/lib
		exists  bool
		want    bool
		wantRun []string
		wantErr string
	}{
		{name: "new host", show: dynamic, dir: "kazari", want: true, wantRun: made},
		{name: "named user", show: "DynamicUser=yes\nStateDirectory=other kazari\nUser=svc\n", dir: "kazari", want: true,
			wantRun: []string{"systemd-run", "--quiet", "--wait", "--collect",
				"--property=DynamicUser=yes", "--property=User=svc", "--property=StateDirectory=kazari", "true"}},
		{name: "directory exists", show: dynamic, dir: "kazari", exists: true},
		{name: "another directory", show: dynamic, dir: "other"},
		{name: "static user", show: "DynamicUser=no\nStateDirectory=kazari\nUser=kazari\n", dir: "kazari"},
		{name: "no systemd", showErr: errors.New("systemctl: executable file not found in $PATH"), dir: "kazari"},
		{name: "systemd-run fails", show: dynamic, dir: "kazari", runErr: errors.New("exit status 1"), wantRun: made,
			wantErr: "start and stop the service once (sudo systemctl start kazari, then sudo systemctl stop kazari)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lib := t.TempDir()
			dataDir := filepath.Join(lib, tt.dir)
			if tt.exists {
				if err := os.Mkdir(dataDir, 0o750); err != nil {
					t.Fatal(err)
				}
			}
			var ran []string
			run := func(_ context.Context, name string, args ...string) ([]byte, error) {
				if name == "systemctl" {
					return []byte(tt.show), tt.showErr
				}
				ran = append([]string{name}, args...)
				return nil, tt.runErr
			}
			got, err := cli.PrepareStateDir(t.Context(), "kazari.service", lib, dataDir, run)
			if got != tt.want || (err == nil) != (tt.wantErr == "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("PrepareStateDir(%s) = %v, %v; want %v, an error with %q", dataDir, got, err, tt.want, tt.wantErr)
			}
			if diff := cmp.Diff(tt.wantRun, ran); diff != "" {
				t.Errorf("PrepareStateDir(%s) ran (-want +got):\n%s", dataDir, diff)
			}
		})
	}
}

// Outside the state directories, systemd is never asked.
func TestPrepareStateDirAsksOnlyForStateDirectories(t *testing.T) {
	run := func(_ context.Context, name string, _ ...string) ([]byte, error) {
		t.Errorf("PrepareStateDir of a directory outside /var/lib ran %s", name)
		return nil, nil
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	if got, err := cli.PrepareStateDir(t.Context(), "kazari.service", "/var/lib", dataDir, run); got || err != nil {
		t.Errorf("PrepareStateDir(%s) = %v, %v; want false, nil", dataDir, got, err)
	}
}
