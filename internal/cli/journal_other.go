//go:build !linux && !darwin

package cli

import "io"

// journald reports false: systemd's journal is on Linux alone.
func journald(string, io.Writer) bool { return false }
