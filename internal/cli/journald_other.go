//go:build !unix

package cli

import "io"

func journald(string, io.Writer) bool { return false }
