//go:build !unix

package dirlock

import "os"

// tryLock always succeeds where flock does not exist: the server runs on
// Linux and macOS, and the Windows build is the client alone.
func tryLock(*os.File) (bool, error) { return true, nil }
