//go:build linux || darwin

package cli_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/PeterBooker/kazari/internal/cli"
)

func TestJournald(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "stream"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	stream := fmt.Sprintf("%d:%d", st.Dev, st.Ino)

	if !cli.Journald(stream, f) {
		t.Error("stderr is the stream JOURNAL_STREAM names, but journald = false")
	}
	if cli.Journald(fmt.Sprintf("%d:%d", st.Dev, st.Ino+1), f) {
		t.Error("journald = true for another inode, as after a redirect")
	}
	if cli.Journald("", f) || cli.Journald(stream, &bytes.Buffer{}) {
		t.Error("journald = true without JOURNAL_STREAM or without a file")
	}
}
