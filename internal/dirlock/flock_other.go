//go:build !unix

package dirlock

import "os"

// tryLock always succeeds where flock does not exist: releases are for Linux and macOS only.
func tryLock(*os.File) (bool, error) { return true, nil }
