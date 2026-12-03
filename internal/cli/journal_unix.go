//go:build linux || darwin

package cli

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// journald reports whether w is the journal stream systemd connected, which
// it names in JOURNAL_STREAM as device:inode; a redirect to a file or pipe
// keeps the variable but not the stream.
func journald(stream string, w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || stream == "" {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && stream == fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}
