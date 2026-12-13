package artifact

import (
	"bufio"
	"context"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/PeterBooker/kazari/internal/bytesize"
)

const sniffLen = 512

// buildFiles returns the files sorted by path with their total size. A nil
// quotaLeft is unlimited. Every blob stored is added to put, on failure too.
func (s *Service) buildFiles(ctx context.Context, base map[string]File, inputs []FileInput, quotaLeft *int64, put *[]string) ([]File, int64, error) {
	type addition struct {
		path string
		in   FileInput
	}
	result := maps.Clone(base)
	if result == nil {
		result = map[string]File{}
	}
	seen := make(map[string]bool, len(inputs))
	var adds []addition
	for _, in := range inputs {
		p, err := ValidatePath(in.Path)
		if err != nil {
			return nil, 0, err
		}
		if seen[p] {
			return nil, 0, Errorf(ErrInvalidArgument, "path %q appears more than once", p)
		}
		seen[p] = true
		if _, ok := result[p]; !ok && in.Delete {
			return nil, 0, Errorf(ErrFileNotFound, "no file %q to delete", p)
		}
		delete(result, p)
		if in.Delete {
			continue
		}
		if in.Content == nil {
			return nil, 0, Errorf(ErrInvalidArgument, "file %q has no content", p)
		}
		if err := ValidateContentType(in.ContentType); err != nil {
			return nil, 0, err
		}
		adds = append(adds, addition{p, in})
	}

	count := len(result) + len(adds)
	if count == 0 {
		return nil, 0, Errorf(ErrInvalidArgument, "a version needs at least one file")
	}
	if count > s.opts.MaxFiles {
		return nil, 0, Errorf(ErrTooManyFiles, "%d files exceeds the limit of %d", count, s.opts.MaxFiles)
	}

	var carried int64
	for _, f := range result {
		carried += f.Size
	}
	versionLeft := s.opts.MaxVersionBytes - carried
	if versionLeft < 0 {
		return nil, 0, Errorf(ErrTooLarge, "the version is over the %s version limit", bytesize.Format(s.opts.MaxVersionBytes))
	}
	if quotaLeft != nil {
		*quotaLeft -= carried + int64(count)*FileChargeBytes
		if *quotaLeft < 0 {
			return nil, 0, Errorf(ErrQuotaExceeded, "the new version would exceed the owner's quota")
		}
	}

	unrecorded := make([]StoredBlob, 0, min(len(adds), recordBatch))
	for _, ad := range adds {
		f, err := s.putFile(ctx, ad.path, ad.in, &versionLeft, quotaLeft, put)
		if err != nil {
			// So a blob the failed publish cannot drop is collected.
			if rerr := s.store.RecordBlobs(context.WithoutCancel(ctx), unrecorded, s.now()); rerr != nil {
				s.opts.Logger.WarnContext(ctx, "artifact: record the blobs of a failed publish", "err", rerr)
			}
			return nil, 0, err
		}
		if b, ok := base[f.Path]; ok && b.Hash == f.Hash {
			f.UploadedBy = b.UploadedBy
		}
		result[f.Path] = f
		unrecorded = append(unrecorded, StoredBlob{Hash: f.Hash, Size: f.Size})
		if len(unrecorded) == recordBatch {
			if err := s.store.RecordBlobs(ctx, unrecorded, s.now()); err != nil {
				return nil, 0, err
			}
			unrecorded = unrecorded[:0]
		}
	}
	if err := s.store.RecordBlobs(ctx, unrecorded, s.now()); err != nil {
		return nil, 0, err
	}

	files := slices.Collect(maps.Values(result))
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	var total int64
	for _, f := range files {
		total += f.Size
	}
	return files, total, nil
}

// recordBatch is how many blobs a publish stores before recording rows. The
// blobMu hold already keeps the collector off them, so rows only matter after
// a crash: at most this many files are left that no row leads to.
const recordBatch = 100

func (s *Service) putFile(ctx context.Context, p string, in FileInput, versionLeft, quotaLeft *int64, put *[]string) (File, error) {
	if in.stored != nil {
		if *versionLeft -= in.stored.Size; *versionLeft < 0 {
			return File{}, Errorf(ErrTooLarge, "the version is over the %s version limit", bytesize.Format(s.opts.MaxVersionBytes))
		}
		if quotaLeft != nil {
			if *quotaLeft -= in.stored.Size; *quotaLeft < 0 {
				return File{}, Errorf(ErrQuotaExceeded, "the new version would exceed the owner's quota")
			}
		}
		return *in.stored, nil
	}
	if n, ok := knownSize(in.Content); ok && n > s.opts.MaxFileBytes {
		return File{}, Errorf(ErrTooLarge, "file %q is %s, over the %s file limit", p, bytesize.Format(n), bytesize.Format(s.opts.MaxFileBytes))
	}
	fileLeft := s.opts.MaxFileBytes
	var r io.Reader = &limitReader{r: in.Content, left: &fileLeft,
		err: Errorf(ErrTooLarge, "file %q is over the %s file limit", p, bytesize.Format(s.opts.MaxFileBytes))}
	r = &limitReader{r: r, left: versionLeft,
		err: Errorf(ErrTooLarge, "the version is over the %s version limit", bytesize.Format(s.opts.MaxVersionBytes))}
	if quotaLeft != nil {
		r = &limitReader{r: r, left: quotaLeft,
			err: Errorf(ErrQuotaExceeded, "the new version would exceed the owner's quota")}
	}

	ct := in.ContentType
	if ct == "" {
		ct = mime.TypeByExtension(path.Ext(p))
	}
	if ct == "" {
		br := bufio.NewReaderSize(r, sniffLen)
		head, err := br.Peek(sniffLen)
		if err != nil && !errors.Is(err, io.EOF) {
			return File{}, domainErr(err)
		}
		ct = http.DetectContentType(head)
		r = br
	}

	hash, size, err := s.blobs.Put(ctx, r)
	if err != nil {
		return File{}, domainErr(err)
	}
	*put = append(*put, hash)
	return File{Path: p, Hash: hash, Size: size, ContentType: ct}, nil
}

// dropBlobs removes what a failed publish stored, so a failure takes no disk
// a quota does not count. The write side of blobMu waits out publishes that
// may have stored the same content; referenced blobs stay. A blob that cannot
// be dropped is left to CollectGarbage.
func (s *Service) dropBlobs(ctx context.Context, hashes []string) {
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	for _, h := range hashes {
		if err := s.dropBlob(ctx, h); err != nil {
			s.opts.Logger.ErrorContext(ctx, "dropping a failed publish's blob", "err", err)
		}
	}
}

// dropBlob deletes the file before the row, as CollectGarbage does.
func (s *Service) dropBlob(ctx context.Context, hash string) error {
	referenced, err := s.store.BlobReferenced(ctx, hash)
	if err != nil || referenced {
		return err
	}
	if err := s.blobs.Delete(ctx, hash); err != nil {
		return err
	}
	return s.store.DeleteBlob(ctx, hash)
}

func domainErr(err error) error {
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	return err
}

// limitReader's left may be shared to enforce a total across files.
type limitReader struct {
	r    io.Reader
	left *int64
	err  error
}

func (l *limitReader) Read(p []byte) (int, error) {
	if *l.left < 0 {
		return 0, l.err
	}
	// Read at most one byte past the limit: enough to detect overflow.
	if int64(len(p)) > *l.left+1 {
		p = p[:*l.left+1]
	}
	n, err := l.r.Read(p)
	*l.left -= int64(n)
	if *l.left < 0 {
		return 0, l.err
	}
	return n, err
}

// knownSize is r's size when it can be told without reading: not for a stream.
func knownSize(r io.Reader) (int64, bool) {
	if v, ok := r.(interface{ Size() int64 }); ok {
		return v.Size(), true
	}
	return 0, false
}
