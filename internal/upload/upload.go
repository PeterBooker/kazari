// Package upload stages bundles that arrive in chunks, or as one archive sent to a URL without a
// credential, so an MCP client with no shell can publish a large artifact and one with a shell
// but no key can send it in one request. Staged files reach artifact.Service as FileInputs.
package upload

import (
	"context"
	"time"
)

type Upload struct {
	ID        string
	Owner     string // handle
	Bytes     int64  // staged so far, all files
	CreatedAt time.Time
	ExpiresAt time.Time
	Files     []StagedFile // sorted by Path
	Archive   *Archive     // nil unless the upload accepts an archive
}

// Archive is the one archive an upload accepts without a credential. The token travels in the URL
// and only its hash is kept; the body must match SHA256 and Bytes exactly, so a leaked URL stages
// only bytes the owner already has.
type Archive struct {
	TokenHash string // hex SHA-256 of the token
	SHA256    string // hex, lower case
	Bytes     int64
	// Path, when set, is where the body is staged as one file; otherwise it is a zip or gzip-compressed tar.
	Path       string
	Attempts   int       // bodies that missed the digest
	ReceivedAt time.Time // zero until the archive arrived
}

type StagedFile struct {
	Path         string
	StagingIndex int // staging file name under <Dir>/<id>/
	Bytes        int64
	ContentType  string
}

type Store interface {
	// Create inserts u without files. With maxOpen > 0 it returns artifact.ErrTooManyUploads when the
	// owner already has that many uploads, expired or not; count and insert are atomic.
	Create(ctx context.Context, u *Upload, maxOpen int) error
	Get(ctx context.Context, id string) (*Upload, error)
	UpsertFile(ctx context.Context, id string, f StagedFile, totalBytes int64) error
	// ReceiveArchive inserts files, sets the total bytes and marks the archive received, all or
	// nothing. An upload whose archive was already received is artifact.ErrUploadNotFound.
	ReceiveArchive(ctx context.Context, id string, files []StagedFile, totalBytes int64, at time.Time) error
	CountArchiveAttempt(ctx context.Context, id string) (int, error)
	Delete(ctx context.Context, id string) error
	ListExpired(ctx context.Context, now time.Time) ([]string, error)
	CountAll(ctx context.Context) (int64, error)
}
