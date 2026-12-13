package middleware

import (
	"errors"
	"io"
	"net/http"
	"time"
)

// Streaming returns a writer for a response of any length: each write renews
// the write deadline, so the response ends when the client stalls longer than
// stall. Lifting the timeout would let a stalled client hold the handler and
// its locks for ever.
func Streaming(w http.ResponseWriter, stall time.Duration) io.Writer {
	return &streamWriter{w: w, rc: http.NewResponseController(w), stall: stall}
}

type streamWriter struct {
	w     http.ResponseWriter
	rc    *http.ResponseController
	stall time.Duration
}

func (s *streamWriter) Write(p []byte) (int, error) {
	// A writer without deadlines, as in a test, is used as is.
	if err := s.rc.SetWriteDeadline(time.Now().Add(s.stall)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return s.w.Write(p)
}

// DownloadStall bounds one write of a Download; a backup holds the one backup slot until it ends.
const DownloadStall = time.Minute

// Download sends headers with the first byte, so until then the response can still be an error.
type Download struct {
	w           http.ResponseWriter
	body        io.Writer
	name        string
	contentType string
	started     bool
}

// NewDownload's name must need no quoting.
func NewDownload(w http.ResponseWriter, name, contentType string) *Download {
	return &Download{w: w, body: Streaming(w, DownloadStall), name: name, contentType: contentType}
}

// Start sends the headers if no write has, as an empty file needs.
func (d *Download) Start() {
	if d.started {
		return
	}
	d.started = true
	h := d.w.Header()
	h.Set("Content-Type", d.contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", `attachment; filename="`+d.name+`"`)
	h.Set("Cache-Control", "no-store")
	h.Del("Content-Length")
	d.w.WriteHeader(http.StatusOK)
}

// Started reports whether the status is sent; a later failure can only cut the connection.
func (d *Download) Started() bool { return d.started }

func (d *Download) Write(p []byte) (int, error) {
	d.Start()
	return d.body.Write(p)
}
