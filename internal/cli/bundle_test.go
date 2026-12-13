package cli_test

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/wire"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func publishBundle(t *testing.T, src string) (result, bundleRequest) {
	t.Helper()
	var got bundleRequest
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/artifacts": func(w http.ResponseWriter, r *http.Request) {
			got = decodeBundleRequest(t, r)
			reply(w, 201, artifact.PublishResult{URL: "https://demo.art.test", Version: 1})
		},
	})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "publish", src, "--slug", "demo")
	return r, got
}

func TestBundle(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"index.html":               "<h1>hi</h1>",
		"b/z.txt":                  "z",
		"a/b/c.js":                 "c",
		"a.css":                    "a",
		".DS_Store":                "junk",
		".git/config":              "secret",
		"sub/.hidden":              "h",
		".well-known/security.txt": "contact",
	})
	if err := os.Symlink(filepath.Join(dir, "index.html"), filepath.Join(dir, "link.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, got := publishBundle(t, dir)
	if r.code != 0 {
		t.Fatalf("publish: %+v", r)
	}
	epoch := time.Unix(0, 0).UTC()
	want := []tarEntry{
		{".well-known/security.txt", "contact", 0o644, epoch, 0, tar.TypeReg},
		{"a.css", "a", 0o644, epoch, 0, tar.TypeReg},
		{"a/b/c.js", "c", 0o644, epoch, 0, tar.TypeReg},
		{"b/z.txt", "z", 0o644, epoch, 0, tar.TypeReg},
		{"index.html", "<h1>hi</h1>", 0o644, epoch, 0, tar.TypeReg},
	}
	if diff := cmp.Diff(want, listTarGz(t, got.raw)); diff != "" {
		t.Errorf("entries (-want +got):\n%s", diff)
	}
}

func TestBundleReproducible(t *testing.T) {
	files := map[string]string{"index.html": "x", "a/b.txt": "y", "big.bin": strings.Repeat("ab", 1<<18)}
	_, first := publishBundle(t, writeTree(t, files))
	dir := writeTree(t, files)
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(dir, "index.html"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "a", "b.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, second := publishBundle(t, dir)
	if len(first.raw) == 0 || !bytes.Equal(first.raw, second.raw) {
		t.Errorf("same tree produced different archives: %d and %d bytes", len(first.raw), len(second.raw))
	}
}

func TestBundleErrors(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{"missing", filepath.Join(t.TempDir(), "nope"), "no such directory"},
		{"not a directory or a file", "/dev/null", "is neither a directory nor a file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runCLI(t, nil, "--url", "http://127.0.0.1:1", "--token", "t", "publish", tt.src, "--slug", "demo")
			if r.code != exitUsage || !strings.Contains(r.stderr, tt.want) {
				t.Errorf("publish %s: %+v, want exit %d and %q", tt.src, r, exitUsage, tt.want)
			}
		})
	}
}

// A server refusing the bundle before reading it must not leave publish waiting on
// the archive.
func TestBundleRefusedEarly(t *testing.T) {
	dir := writeTree(t, map[string]string{"big.bin": strings.Repeat("\x01", 4<<20)})
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/artifacts": replyWith(http.StatusRequestEntityTooLarge,
			wire.ErrorResponse{Error: wire.Error{Code: errcode.TooLarge, Message: "bundle over 1 MiB"}}),
	})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "publish", dir, "--slug", "demo")
	if r.code != exitError || !strings.Contains(r.stderr, "too_large") {
		t.Errorf("publish refused early: %+v", r)
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

// A read that fails after the hashed bytes proves nothing about the file, so it is not taken as unchanged.
func TestUnchangedAfter(t *testing.T) {
	h := sha256.New()
	sum := hex.EncodeToString(h.Sum(nil))
	failing := errors.New("i/o error")
	tests := []struct {
		name     string
		r        io.Reader
		sum      string
		wantSame bool
		wantErr  error
	}{
		{"at the end", strings.NewReader(""), sum, true, nil},
		{"grown", strings.NewReader("x"), sum, false, nil},
		{"other content", strings.NewReader(""), "00", false, nil},
		{"read fails", failingReader{failing}, sum, false, failing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			same, err := cli.UnchangedAfter(tt.r, h, tt.sum)
			if same != tt.wantSame || !errors.Is(err, tt.wantErr) {
				t.Errorf("UnchangedAfter = %t, %v; want %t, %v", same, err, tt.wantSame, tt.wantErr)
			}
		})
	}
}
