package upload

import "time"

// BeginBody is the optional body of POST /uploads. Both fields
// together ask for an archive URL; the response then carries archive_url.
type BeginBody struct {
	ArchiveSHA256 string `json:"archive_sha256,omitempty"`
	ArchiveBytes  int64  `json:"archive_bytes,omitempty"`
	ArchivePath   string `json:"archive_path,omitempty"`
}

// View describes an upload. ArchiveURL is set when the upload was begun
// with a digest: a PUT of the archive to it needs no credential.
type View struct {
	UploadID      string    `json:"upload_id"`
	ExpiresAt     time.Time `json:"expires_at"`
	MaxChunkBytes int64     `json:"max_chunk_bytes"`
	MaxTotalBytes int64     `json:"max_total_bytes"`
	ArchiveURL    string    `json:"archive_url,omitempty"`
}

type ArchiveResult struct {
	UploadID string `json:"upload_id"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
}

type ChunkResult struct {
	Path          string `json:"path"`
	BytesReceived int64  `json:"bytes_received"`
}

// View leaves ArchiveURL to the caller, which holds the token.
func (u *Upload) View(maxChunk, maxTotal int64) View {
	return View{UploadID: u.ID, ExpiresAt: u.ExpiresAt, MaxChunkBytes: maxChunk, MaxTotalBytes: maxTotal}
}

func (f StagedFile) View() ChunkResult {
	return ChunkResult{Path: f.Path, BytesReceived: f.Bytes}
}
