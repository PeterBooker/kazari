package backup

import (
	"io/fs"
	"os"
	"path/filepath"
)

// A backup is only worth keeping once it is on the disk: the oldest are removed
// after a new one is written, and a restore replaces the data it copies over.

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// syncDirs flushes the entries of every directory under root, root included:
// a file written or linked there is found again after a power loss.
func syncDirs(root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return syncDir(path)
	})
}
