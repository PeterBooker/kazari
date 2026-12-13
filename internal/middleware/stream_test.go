package middleware_test

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/middleware"
)

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
	err       error
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)
	return d.err
}

// The deadline is renewed, never lifted: a stalled reader must free the backup for the next caller.
func TestDownload(t *testing.T) {
	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	rec.Header().Set("Content-Length", "1")
	out := middleware.NewDownload(rec, "kazari.tar", "application/x-tar")
	if out.Started() {
		t.Fatal("Started before a write = true")
	}
	began := time.Now()
	const part = "part of the archive"
	for range 3 {
		if _, err := out.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	out.Start()
	if !out.Started() || rec.Code != http.StatusOK || rec.Body.String() != part+part+part {
		t.Errorf("after three writes: started %t, status %d, body %q", out.Started(), rec.Code, rec.Body)
	}
	want := http.Header{
		"Content-Type":           {"application/x-tar"},
		"X-Content-Type-Options": {"nosniff"},
		"Content-Disposition":    {`attachment; filename="kazari.tar"`},
		"Cache-Control":          {"no-store"},
	}
	if diff := cmp.Diff(want, rec.Header()); diff != "" {
		t.Errorf("headers (-want +got):\n%s", diff)
	}
	if len(rec.deadlines) != 3 {
		t.Fatalf("deadlines set = %d, want one per write", len(rec.deadlines))
	}
	for _, d := range rec.deadlines {
		if d.Before(began.Add(middleware.DownloadStall)) || d.After(time.Now().Add(middleware.DownloadStall)) {
			t.Errorf("deadline %v is not %v after its write", d, middleware.DownloadStall)
		}
	}
}

func TestStreaming(t *testing.T) {
	const size = 64 << 20
	done := make(chan error, 2)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := middleware.Streaming(w, 200*time.Millisecond)
		chunk := make([]byte, 64<<10)
		var err error
		for written := 0; written < size && err == nil; written += len(chunk) {
			_, err = out.Write(chunk)
		}
		done <- err
	}))
	// Shorter than the response takes: the write timeout must not be what ends it.
	srv.Config.WriteTimeout = time.Hour
	srv.Start()
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil || n != size {
		t.Fatalf("a client that reads got %d bytes, %v; want %d", n, err, size)
	}
	if err := <-done; err != nil {
		t.Fatalf("the handler of a client that reads: %v", err)
	}

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("the handler of a stalled client wrote everything")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the handler of a stalled client is still writing")
	}
}

// Without its deadline a write could stall for ever, so it is not made.
func TestStreamingDeadline(t *testing.T) {
	rec := httptest.NewRecorder()
	if _, err := middleware.Streaming(rec, time.Minute).Write([]byte("data")); err != nil || rec.Body.String() != "data" {
		t.Errorf("without deadlines: Write = %v, body %q; want nil, \"data\"", err, rec.Body)
	}
	failing := errors.New("connection closed")
	dr := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), err: failing}
	if _, err := middleware.Streaming(dr, time.Minute).Write([]byte("data")); !errors.Is(err, failing) || dr.Body.Len() != 0 {
		t.Errorf("with a failing deadline: Write = %v, body %q; want %v and nothing written", err, dr.Body, failing)
	}
}
