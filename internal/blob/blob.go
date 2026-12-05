// Package blob stores content-addressed byte streams. Limits and validation
// belong to the caller.
package blob

import (
	"errors"
	"time"
)

var ErrNotFound = errors.New("blob: not found")

// Info describes a stored blob, as a listing yields it. ModTime is when it
// was last written: a Put of content already stored leaves it as it was.
type Info struct {
	Hash    string
	Size    int64
	ModTime time.Time
}
