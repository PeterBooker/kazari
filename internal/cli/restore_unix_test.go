//go:build unix

package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// An archive read from a pipe, as with <(ssh host cat backup.tar), is read once only.
func TestRestoreArchiveFromPipe(t *testing.T) {
	_, env, _ := startLocal(t)
	r := runCLI(t, env, "admin", "backup", "-")
	if r.code != 0 {
		t.Fatalf("admin backup -: %+v", r)
	}
	pipe := filepath.Join(t.TempDir(), "backup.tar")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(pipe, os.O_WRONLY, 0)
		if err != nil {
			wrote <- err
			return
		}
		_, err = f.WriteString(r.stdout)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		wrote <- err
	}()
	t.Cleanup(func() {
		// Unblocks the writer when the restore never opened the pipe.
		if f, err := os.OpenFile(pipe, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		<-wrote
	})

	target := filepath.Join(t.TempDir(), "data")
	if r := runCLI(t, env, "admin", "restore-backup", pipe, "--data-dir", target); r.code != 0 || !strings.Contains(r.stdout, "into "+target) {
		t.Errorf("restore of an archive from a pipe: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(target, "kazari.db")); err != nil {
		t.Errorf("kazari.db restored from a pipe: %v", err)
	}
}
