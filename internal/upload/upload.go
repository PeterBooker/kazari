// Package upload stages bundles that arrive in chunks, or as one archive sent to a URL without a
// credential, so an MCP client with no shell can publish a large artifact and one with a shell
// but no key can send it in one request. Staged files reach artifact.Service as FileInputs.
package upload

import (
	"net/url"
	"strings"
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

// ArchiveURL is where the archive is PUT; the token travels in the query, as presigned URLs do, so a shell needs one plain URL.
func ArchiveURL(base, id, token string) string {
	return strings.TrimSuffix(base, "/") + "/uploads/" + url.PathEscape(id) + "/archive?token=" + url.QueryEscape(token)
}
