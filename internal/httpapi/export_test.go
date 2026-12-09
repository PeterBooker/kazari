package httpapi

import (
	"io"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/httpx"
)

// UserRoutes lets a test tell when a route is added: the API's own, then those registered.
func UserRoutes(registered *httpx.Registry) []string {
	var out []string
	for _, rt := range append((&userAPI{}).routes(), registered.Routes()...) {
		out = append(out, rt.Pattern)
	}
	return out
}

func ReadZip(ra io.ReaderAt, size int64, maxFiles int) ([]artifact.FileInput, error) {
	return readZip(ra, size, maxFiles)
}

const (
	ZipRecordBytes = zipRecordBytes
	ZipEndBytes    = zipEndBytes
)

func ZipDirectory(ra io.ReaderAt, size int64) (records uint64, span int64, err error) {
	return zipDirectory(ra, size)
}

// ReadBundle spills into dir until the returned function is called.
func ReadBundle(r io.Reader, dir string, limit int64) ([]artifact.FileInput, func() error, error) {
	b, err := readBundle(r, dir, limit)
	if err != nil {
		return nil, nil, err
	}
	return b.files, b.Close, nil
}
