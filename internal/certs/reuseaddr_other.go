//go:build !unix

package certs

import "syscall"

// Windows has no systemd-resolved, and its SO_REUSEADDR would let another program take the port.
func reuseAddr(_, _ string, _ syscall.RawConn) error { return nil }
