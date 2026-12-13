//go:build linux || darwin

package cli

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// False for /dev/null, though it is a character device too.
func IsTerminal(stream any) bool {
	f, ok := stream.(*os.File)
	if !ok {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlGetTermios)
	return err == nil
}

// Runs read with echo off, or as is when r is not a terminal that allows that.
func withoutEcho(r io.Reader, read func() error) (err error) {
	f, ok := r.(*os.File)
	if !ok {
		return read()
	}
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return read()
	}
	quiet := *old
	quiet.Lflag &^= unix.ECHO
	quiet.Lflag |= unix.ICANON | unix.ISIG
	quiet.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &quiet); err != nil {
		return read()
	}
	// Echo left off would hide what the person types next in the shell.
	defer func() {
		if rerr := unix.IoctlSetTermios(fd, ioctlSetTermios, old); rerr != nil && err == nil {
			err = fmt.Errorf("turn echo back on: %w", rerr)
		}
	}()
	return read()
}
