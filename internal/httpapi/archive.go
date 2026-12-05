package httpapi

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/upload"
)

// receiveArchive is the one route without a credential; the URL token stands for
// one. The body is read only once the token opens an upload, capped at the
// declared size and kept only if it hashes to the declared digest, so a leaked
// URL stages nothing but bytes the owner already has.
func (h *userAPI) receiveArchive(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	ctx := r.Context()
	id, token := r.PathValue("id"), r.URL.Query().Get("token")
	u, err := h.d.Uploads.Archive(ctx, id, token)
	if err != nil {
		return err
	}
	want := u.Archive

	spill, err := os.CreateTemp(h.o.TempDir, spillPrefix+"*")
	if err != nil {
		return fmt.Errorf("httpapi: spill archive: %w", err)
	}
	defer func() {
		if err := errors.Join(spill.Close(), os.Remove(spill.Name())); err != nil {
			h.log.ErrorContext(ctx, "httpapi: remove archive spill", "err", err)
		}
	}()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(spill, sum), http.MaxBytesReader(w, r.Body, want.Bytes))
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		return h.rejectArchive(ctx, id, token, fmt.Sprintf("the body is longer than the %d bytes declared", want.Bytes))
	case err != nil:
		return httpx.BodyError("reading the archive", err)
	}
	got := hex.EncodeToString(sum.Sum(nil))
	if n != want.Bytes || subtle.ConstantTimeCompare([]byte(got), []byte(want.SHA256)) != 1 {
		return h.rejectArchive(ctx, id, token,
			fmt.Sprintf("the body has %d bytes and sha256 %s, not what the upload was begun with", n, got))
	}

	files, closeFiles, err := h.readArchive(ctx, spill, n, want.Path)
	if err != nil {
		return h.dropArchive(ctx, u, err)
	}
	defer closeFiles()
	staged, err := h.d.Uploads.ReceiveArchive(ctx, id, token, files)
	switch {
	case errors.Is(err, artifact.ErrUploadNotFound):
		return err
	case err != nil:
		return removedArchive(err)
	}
	httpx.WriteJSON(w, http.StatusOK, api.ArchiveResult{UploadID: staged.ID, Files: len(staged.Files), Bytes: staged.Bytes})
	return nil
}

func (h *userAPI) rejectArchive(ctx context.Context, id, token, why string) error {
	left, err := h.d.Uploads.RejectArchive(ctx, id, token)
	if err != nil {
		return err
	}
	if left == 0 {
		return artifact.Errorf(artifact.ErrDigestMismatch, "%s; the upload is removed, begin a new one", why)
	}
	return artifact.Errorf(artifact.ErrDigestMismatch, "%s; %d more attempts", why, left)
}

// dropArchive: the same bytes would fail again, so holding the slot until the TTL would only block the next attempt.
func (h *userAPI) dropArchive(ctx context.Context, u *upload.Upload, err error) error {
	if aerr := h.d.Uploads.Abort(ctx, u.Owner, u.ID); aerr != nil && !errors.Is(aerr, artifact.ErrUploadNotFound) {
		h.log.ErrorContext(ctx, "httpapi: drop archive upload", "upload", u.ID, "err", aerr)
	}
	return removedArchive(err)
}

// removedArchive tells the sender the next step is a new begin_upload, not a retry.
func removedArchive(err error) error {
	if ae, ok := errors.AsType[*artifact.Error](err); ok {
		return artifact.Errorf(ae, "%s; the upload is removed, begin a new one", ae.Message)
	}
	return err
}

// readArchive sniffs the first bytes, as Content-Type may be unset. With the
// upload's path the body is one file at that path, whatever it looks like.
func (h *userAPI) readArchive(ctx context.Context, spill *os.File, size int64, path string) ([]artifact.FileInput, func(), error) {
	if path != "" {
		return []artifact.FileInput{{Path: path, Content: io.NewSectionReader(spill, 0, size)}}, func() {}, nil
	}
	var head [2]byte
	if _, err := spill.ReadAt(head[:], 0); err != nil {
		return nil, nil, httpx.Invalid("the archive is too short to be a zip or a gzip-compressed tar")
	}
	switch head {
	case [2]byte{'P', 'K'}:
		files, err := readZip(spill, size, h.d.Uploads.MaxFiles())
		return files, func() {}, err
	case [2]byte{0x1f, 0x8b}:
		b, err := readBundle(io.NewSectionReader(spill, 0, size), h.o.TempDir, h.o.MaxBodyBytes)
		if err != nil {
			return nil, nil, err
		}
		return b.files, func() { h.closeBundle(ctx, b) }, nil
	}
	return nil, nil, httpx.Invalid("the archive is neither a zip nor a gzip-compressed tar; to send one file as it is, begin the upload with archive_path")
}

// readZip inflates entries only when read, after the upload service accepts the
// path and has room, and stops listing at maxFiles so a huge central directory
// is not held in memory. The reader's own name check is not relied on. The
// compressed sizes of all records, skipped ones too, must fit the archive: an
// entry reads at most its compressed size, so this bounds the whole inflate input
// even when records share bytes, and comparing against what is left cannot wrap.
func readZip(ra io.ReaderAt, size int64, maxFiles int) ([]artifact.FileInput, error) {
	zr, err := zip.NewReader(ra, size)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, httpx.Invalid("the archive is not a valid zip: %v", err)
	}
	var files []artifact.FileInput
	var compressed uint64
	for _, f := range zr.File {
		if f.CompressedSize64 > uint64(size)-compressed {
			return nil, httpx.Invalid("the zip entries overlap or exceed the archive size")
		}
		compressed += f.CompressedSize64
		if !f.Mode().IsRegular() {
			continue
		}
		name := f.Name
		for strings.HasPrefix(name, "./") {
			name = name[2:]
		}
		if name == "" {
			continue
		}
		if len(name) > artifact.PathMaxBytes {
			return nil, artifact.Errorf(artifact.ErrInvalidPath, "archive entry name longer than %d bytes", artifact.PathMaxBytes)
		}
		if len(files) >= maxFiles {
			return nil, artifact.Errorf(artifact.ErrTooManyFiles, "more than %d files in one upload", maxFiles)
		}
		files = append(files, artifact.FileInput{Path: name, Content: &zipEntry{f: f}})
	}
	return files, nil
}

type zipEntry struct {
	f  *zip.File
	rc io.ReadCloser
}

// Size is enforced by the zip reader: an entry inflating to more or less fails.
func (e *zipEntry) Size() int64 { return int64(e.f.UncompressedSize64) }

func (e *zipEntry) Read(p []byte) (int, error) {
	if e.rc == nil {
		rc, err := e.f.Open()
		if err != nil {
			return 0, zipErr(e.f.Name, err)
		}
		e.rc = rc
	}
	n, err := e.rc.Read(p)
	switch {
	case errors.Is(err, io.EOF):
		if cerr := e.rc.Close(); cerr != nil {
			return n, zipErr(e.f.Name, cerr)
		}
		e.rc = io.NopCloser(strings.NewReader(""))
	case err != nil:
		return n, zipErr(e.f.Name, err)
	}
	return n, err
}

// zipErr blames the server for a spill read failure, else the archive.
func zipErr(name string, err error) error {
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return fmt.Errorf("httpapi: read archive spill: %w", err)
	}
	return httpx.Invalid("the zip entry %q cannot be read: %v", name, err)
}
