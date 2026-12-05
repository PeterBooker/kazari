// Package disk reports how full a filesystem is and how much a directory
// tree holds.
package disk

import (
	"errors"
	"io/fs"
	"path/filepath"
)

var ErrUnsupported = errors.New("disk: usage is not supported on this platform")

// TreeSize leaves out a file that disappears during the walk; a missing root holds nothing.
func TreeSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}
