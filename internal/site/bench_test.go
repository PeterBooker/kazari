package site

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/blob"
)

// BenchmarkCompressedJS requests a 1 MiB script in each coding, from a hit and a
// miss, and reports the encoded size.
func BenchmarkCompressedJS(b *testing.B) {
	blobs, err := blob.NewFS(b.TempDir(), blob.Options{})
	if err != nil {
		b.Fatal(err)
	}
	var js strings.Builder
	for i := 0; js.Len() < 1<<20; i++ {
		fmt.Fprintf(&js, "export function item%d(x) { return compute(x, %d, 'label-%d'); }\n", i, i*7919%10007, i)
	}
	hash, size, err := blobs.Put(context.Background(), strings.NewReader(js.String()[:1<<20]))
	if err != nil {
		b.Fatal(err)
	}
	p := &artifact.Published{ArtifactID: 1, Slug: "bench", VersionID: 1, VersionNumber: 1, Visibility: artifact.Public}
	p.DeriveFlags()
	res := &fakeResolver{
		latest:   map[string]*artifact.Published{"bench": p},
		versions: map[string]map[int]*artifact.Published{"bench": {1: p}},
		files: map[int64]map[string]artifact.File{1: {
			"app.js": {Path: "app.js", Hash: hash, Size: size, ContentType: "text/javascript"},
		}},
	}
	opts := Options{BaseDomain: testBase, Logger: slog.New(slog.DiscardHandler), CompressionCache: DefaultCompressionCache}
	serve := func(b *testing.B, h http.Handler, name string) int {
		b.Helper()
		req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		req.Host = "bench." + testBase
		req.Header.Set("Accept-Encoding", name)
		w := &discardWriter{header: http.Header{}}
		h.ServeHTTP(w, req)
		if w.status != http.StatusOK || w.header.Get("Content-Encoding") != name {
			b.Fatalf("GET /app.js: status %d, encoding %q, want 200 in %s", w.status, w.header.Get("Content-Encoding"), name)
		}
		n, _ := strconv.Atoi(w.header.Get("Content-Length"))
		return n
	}
	for _, cd := range codings {
		b.Run(cd.name+"/hit", func(b *testing.B) {
			h := NewHandler(res, blobs, opts)
			encoded := serve(b, h, cd.name)
			b.SetBytes(size)
			b.ReportAllocs()
			for b.Loop() {
				serve(b, h, cd.name)
			}
			b.ReportMetric(float64(encoded), "encoded-bytes")
		})
		b.Run(cd.name+"/miss", func(b *testing.B) {
			b.SetBytes(size)
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				h := NewHandler(res, blobs, opts)
				b.StartTimer()
				serve(b, h, cd.name)
			}
		})
	}
}

type discardWriter struct {
	header http.Header
	status int
}

func (d *discardWriter) Header() http.Header { return d.header }

func (d *discardWriter) WriteHeader(status int) {
	if d.status == 0 {
		d.status = status
	}
}

func (d *discardWriter) Write(p []byte) (int, error) {
	d.WriteHeader(http.StatusOK)
	return len(p), nil
}

// ReadFrom keeps the copy buffer of io.Copy out of the numbers: net/http's
// writer takes it from a pool, or hands a file to the kernel.
func (d *discardWriter) ReadFrom(r io.Reader) (int64, error) {
	d.WriteHeader(http.StatusOK)
	return io.Copy(io.Discard, r)
}

// BenchmarkServe is the handler alone, on a resolver in memory: what a request
// for a file costs beside the two lookups BenchmarkSiteServe pays for.
func BenchmarkServe(b *testing.B) {
	blobs, err := blob.NewFS(b.TempDir(), blob.Options{})
	if err != nil {
		b.Fatal(err)
	}
	files := map[string]artifact.File{}
	for _, f := range []struct{ path, contentType, body string }{
		{"index.html", "text/html", "<!doctype html><title>Bench</title>" + strings.Repeat("x", 5<<10)},
		{"app.css", "text/css", strings.Repeat("body{margin:0}", 150)},
	} {
		hash, size, err := blobs.Put(context.Background(), strings.NewReader(f.body))
		if err != nil {
			b.Fatal(err)
		}
		files[f.path] = artifact.File{Path: f.path, Hash: hash, Size: size, ContentType: f.contentType}
	}
	p := &artifact.Published{ArtifactID: 1, Slug: "bench", VersionID: 1, VersionNumber: 1, Visibility: artifact.Public}
	p.DeriveFlags()
	res := &fakeResolver{
		latest:   map[string]*artifact.Published{"bench": p},
		versions: map[string]map[int]*artifact.Published{"bench": {1: p}},
		files:    map[int64]map[string]artifact.File{1: files},
	}
	h := NewHandler(res, blobs, Options{BaseDomain: testBase, Logger: slog.New(slog.DiscardHandler), URL: testURL,
		DefaultCSP: "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'"})

	for _, bc := range []struct {
		name, host, path, etag string
		status                 int
	}{
		{name: "page", host: "bench", path: "/", status: http.StatusOK},
		{name: "asset", host: "bench", path: "/app.css", status: http.StatusOK},
		{name: "not-modified", host: "bench", path: "/app.css", etag: `"` + files["app.css"].Hash + `"`, status: http.StatusNotModified},
		{name: "version", host: "bench--v1", path: "/app.css", status: http.StatusOK},
		{name: "not-found", host: "bench", path: "/missing.css", status: http.StatusNotFound},
	} {
		b.Run(bc.name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodGet, bc.path, nil)
			req.Host = bc.host + "." + testBase
			if bc.etag != "" {
				req.Header.Set("If-None-Match", bc.etag)
			}
			w := &discardWriter{header: http.Header{}}
			b.ReportAllocs()
			for b.Loop() {
				clear(w.header)
				w.status = 0
				h.ServeHTTP(w, req)
				if w.status != bc.status {
					b.Fatalf("GET %s on %s: status %d, want %d", bc.path, bc.host, w.status, bc.status)
				}
			}
		})
	}
}

func BenchmarkParseHost(b *testing.B) {
	for _, bc := range []struct{ name, host string }{
		{"published", "bench." + testBase},
		{"version", "quarterly-report--v12." + testBase + ":8443"},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, ok := ParseHost(bc.host, testBase); !ok {
					b.Fatalf("ParseHost(%q, %q) not ok", bc.host, testBase)
				}
			}
		})
	}
}

func BenchmarkCleanPath(b *testing.B) {
	for _, bc := range []struct{ name, path string }{
		{"root", "/"},
		{"file", "/assets/css/main.css"},
		{"directory", "/docs/guide/"},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, ok := cleanPath(bc.path); !ok {
					b.Fatalf("cleanPath(%q) not ok", bc.path)
				}
			}
		})
	}
}
