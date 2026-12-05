// Package blob stores content-addressed byte streams. Limits and validation
// belong to the caller, so an S3 implementation needs none.
package blob

import (
	"context"
	"errors"
	"io"
	"time"
)

var ErrNotFound = errors.New("blob: not found")

type Store interface {
	// Put is idempotent for the same content, and a partial blob is never
	// visible.
	Put(ctx context.Context, r io.Reader) (hash string, size int64, err error)
	Open(ctx context.Context, hash string) (io.ReadSeekCloser, error)
	Stat(ctx context.Context, hash string) (size int64, err error)
	// Delete of an unknown hash is not an error.
	Delete(ctx context.Context, hash string) error
}

// Info describes a stored blob, as a listing yields it. ModTime is when it
// was last written: a Put of content already stored leaves it as it was.
type Info struct {
	Hash    string
	Size    int64
	ModTime time.Time
}
