package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"strings"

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
	httpx.WriteJSON(w, http.StatusOK, upload.ArchiveResult{UploadID: staged.ID, Files: len(staged.Files), Bytes: staged.Bytes})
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

const (
	zipRecordBytes    = 46 // a central directory record, before its name, extra fields and comment
	zipEndBytes       = 22 // the end record, before the archive comment
	zip64EndBytes     = 56
	zip64LocatorBytes = 20
	// As far back as archive/zip looks for the end record: a shorter search
	// would refuse an archive it reads.
	zipEndSearch = 65 << 10
	// Twice a record with the longest path: room for extra fields as long as
	// the name, as Info-ZIP's Unicode path is, or for a directory's record
	// beside every file's. Most records are a tenth of that or less, which
	// leaves entries that are not listed many times the room of the files.
	zipDirectoryBytesPerFile = 2 * (zipRecordBytes + artifact.PathMaxBytes)
)

// zipDirectoryLimit adds the end records with the longest comment, as the
// directory is measured to the end of the archive.
func zipDirectoryLimit(maxFiles int) int64 {
	return int64(maxFiles)*zipDirectoryBytesPerFile + zip64EndBytes + zip64LocatorBytes + zipEndBytes + math.MaxUint16
}

// zipRecordAt is archive/zip's test of the declared offset: a signature and
// room for the name, extra fields and comment the record declares.
func zipRecordAt(ra io.ReaderAt, at, size int64) bool {
	var record [zipRecordBytes]byte
	if at > size-zipRecordBytes {
		return false
	}
	if n, _ := ra.ReadAt(record[:], at); n < len(record) {
		return false
	}
	le := binary.LittleEndian
	rest := int64(le.Uint16(record[28:])) + int64(le.Uint16(record[30:])) + int64(le.Uint16(record[32:]))
	return le.Uint32(record[:]) == 0x02014b50 && rest <= size-zipRecordBytes-at
}

// zipDirectory reads the end record as archive/zip does and returns the records
// it declares and the bytes from the offset the reader starts at to the end of
// the archive. The reader makes room for the declared count, then parses
// records until one is malformed, whatever the declared size; it compares only
// the low 16 bits of the count. It starts where the declared size puts the
// directory, which is right for a zip that follows other bytes, unless the
// declared offset is earlier and holds a record.
func zipDirectory(ra io.ReaderAt, size int64) (records uint64, span int64, err error) {
	le := binary.LittleEndian
	tail := make([]byte, min(size, zipEndSearch))
	if _, err := ra.ReadAt(tail, size-int64(len(tail))); err != nil && !errors.Is(err, io.EOF) {
		return 0, 0, err
	}
	at := bytes.LastIndex(tail[:max(len(tail)-zipEndBytes+4, 0)], []byte("PK\x05\x06"))
	if at < 0 || at+zipEndBytes+int(le.Uint16(tail[at+20:])) > len(tail) {
		return 0, 0, zip.ErrFormat
	}
	endAt := size - int64(len(tail)) + int64(at)
	records = uint64(le.Uint16(tail[at+10:]))
	dirBytes, dirAt := uint64(le.Uint32(tail[at+12:])), uint64(le.Uint32(tail[at+16:]))

	if (records == math.MaxUint16 || dirBytes == math.MaxUint32 || dirAt == math.MaxUint32) && endAt >= zip64LocatorBytes {
		var locator [zip64LocatorBytes]byte
		if _, err := ra.ReadAt(locator[:], endAt-zip64LocatorBytes); err != nil {
			return 0, 0, err
		}
		end64At := int64(le.Uint64(locator[8:]))
		if le.Uint32(locator[:]) == 0x07064b50 && le.Uint32(locator[4:]) == 0 && le.Uint32(locator[16:]) == 1 && end64At >= 0 {
			var end64 [zip64EndBytes]byte
			if _, err := ra.ReadAt(end64[:], end64At); err != nil {
				return 0, 0, err
			}
			if le.Uint32(end64[:]) != 0x06064b50 {
				return 0, 0, zip.ErrFormat
			}
			records, dirBytes, dirAt = le.Uint64(end64[32:]), le.Uint64(end64[40:]), le.Uint64(end64[48:])
			endAt = end64At
		}
	}

	if dirBytes > math.MaxInt64 || dirAt > math.MaxInt64 {
		return 0, 0, zip.ErrFormat
	}
	start := endAt - int64(dirBytes)
	if start < 0 || start >= size {
		return 0, 0, zip.ErrFormat
	}
	if declared := int64(dirAt); declared < start && zipRecordAt(ra, declared, size) {
		start = declared
	}
	return records, size - start, nil
}

// readZip inflates entries only when read, after the upload service accepts the
// path and has room. The reader holds every record of the central directory in
// memory, the ones this skips too, so a directory larger than maxFiles files
// need is refused before it is parsed. The reader's own name check is not
// relied on. The compressed sizes of all records, skipped ones too, must fit
// the archive: an entry reads at most its compressed size, so this bounds the
// whole inflate input even when records share bytes, and comparing against what
// is left cannot wrap.
func readZip(ra io.ReaderAt, size int64, maxFiles int) ([]artifact.FileInput, error) {
	records, span, err := zipDirectory(ra, size)
	if err != nil {
		return nil, httpx.Invalid("the archive is not a valid zip: %v", err)
	}
	limit := zipDirectoryLimit(maxFiles)
	if span > limit {
		return nil, artifact.Errorf(artifact.ErrTooManyFiles, "the zip lists more entries than the %d files of one upload need", maxFiles)
	}
	if records > uint64(limit)/zipRecordBytes {
		return nil, httpx.Invalid("the archive is not a valid zip: it declares %d entries, more than its directory holds", records)
	}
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
