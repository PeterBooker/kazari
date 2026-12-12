package backup_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/backup"
)

func archiveOf(tb testing.TB, hdrs ...tar.Header) []byte {
	tb.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range hdrs {
		body := []byte(nil)
		if h.Typeflag == tar.TypeReg {
			body = []byte("content of " + h.Name)
		}
		h.Size, h.Mode = int64(len(body)), 0o777
		if err := tw.WriteHeader(&h); err != nil {
			tb.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// maxFuzzedBytes caps what an archive may claim: a sparse entry declares any size in a few bytes and Extract writes all of it.
const maxFuzzedBytes = 1 << 20

func FuzzExtract(f *testing.F) {
	whole := archiveOf(f,
		tar.Header{Typeflag: tar.TypeReg, Name: "kazari.db"},
		tar.Header{Typeflag: tar.TypeDir, Name: "blobs/"},
		tar.Header{Typeflag: tar.TypeReg, Name: "blobs/ab/abcdef"})
	f.Add(whole)
	f.Add(whole[:len(whole)/2])
	f.Add(archiveOf(f))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "../escape"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "/etc/passwd"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "a/../../escape"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "a/../b"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeSymlink, Name: "link", Linkname: "/etc"}, tar.Header{Typeflag: tar.TypeReg, Name: "link/x"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeLink, Name: "hard", Linkname: "kazari.db"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeFifo, Name: "fifo"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "twice"}, tar.Header{Typeflag: tar.TypeReg, Name: "twice"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "x"}, tar.Header{Typeflag: tar.TypeDir, Name: "x/"}))
	f.Add([]byte("not an archive"))

	f.Fuzz(func(t *testing.T, data []byte) {
		type file struct {
			name string
			body []byte
		}
		var files []file
		safe, complete := true, false
		var claimed int64
		for tr := tar.NewReader(bytes.NewReader(data)); ; {
			hdr, err := tr.Next()
			if err != nil {
				complete = errors.Is(err, io.EOF)
				break
			}
			if claimed += hdr.Size; hdr.Size < 0 || claimed > maxFuzzedBytes {
				return
			}
			body, err := io.ReadAll(tr)
			if err != nil {
				break
			}
			switch {
			case !filepath.IsLocal(filepath.FromSlash(hdr.Name)):
				safe = false
			case hdr.Typeflag == tar.TypeReg:
				files = append(files, file{hdr.Name, body})
			case hdr.Typeflag != tar.TypeDir:
				safe = false
			}
		}

		parent := t.TempDir()
		dir := filepath.Join(parent, "data")
		err := backup.Extract(bytes.NewReader(data), dir)

		beside, rerr := os.ReadDir(parent)
		if rerr != nil || len(beside) != 1 || beside[0].Name() != "data" {
			t.Errorf("Extract left %v beside the directory (%v), want only the directory", beside, rerr)
		}
		werr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if mode := info.Mode(); !(mode.IsDir() || mode.IsRegular()) || mode.Perm()&0o077 != 0 {
				t.Errorf("Extract made %s with mode %v, want a file or directory of its owner alone", p, mode)
			}
			return nil
		})
		if werr != nil {
			t.Errorf("walking what Extract made: %v", werr)
		}
		if err != nil {
			return
		}
		if !safe || !complete {
			t.Errorf("Extract = nil, want an error (every entry safe: %v, archive read to its end: %v)", safe, complete)
		}
		for _, f := range files {
			got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.name)))
			if err != nil || !bytes.Equal(got, f.body) {
				t.Errorf("Extract wrote %q (%v) to %s, want %q", got, err, f.name, f.body)
			}
		}
	})
}

func FuzzReadHeld(f *testing.F) {
	a, b := strings.Repeat("a", 64), strings.Repeat("0b", 32)
	f.Add(a + "\n" + b + "\n")
	f.Add(a + "\r\n\n" + a)
	f.Add(strings.ToUpper(a))
	f.Add("../" + a)
	f.Add("")
	f.Fuzz(func(t *testing.T, list string) {
		h, err := backup.ReadHeld(strings.NewReader(list))
		if err != nil {
			if !errors.Is(err, backup.ErrHeld) {
				t.Errorf("ReadHeld(%q) = %v, want ErrHeld or nil", list, err)
			}
			return
		}
		n := 0
		for line := range strings.Lines(list) {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			n++
			if !h.Holds(line) {
				t.Errorf("ReadHeld(%q) does not hold its line %q", list, line)
			}
			if filepath.Base(line) != line || len(line) != 64 {
				t.Errorf("ReadHeld(%q) took %q for a hash", list, line)
			}
		}
		if h.Len() > n {
			t.Errorf("ReadHeld(%q) holds %d hashes of %d lines", list, h.Len(), n)
		}
	})
}

// Update names files itself and removes others: neither reaches outside the directory.
func FuzzUpdate(f *testing.F) {
	gone := func(list string) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "gone", Size: int64(len(list)), Mode: 0o600})
		_, _ = tw.Write([]byte(list))
		_ = tw.Close()
		return buf.Bytes()
	}
	held := strings.Repeat("ab", 32)
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "kazari.db"}, tar.Header{Typeflag: tar.TypeReg, Name: "blobs/cd/cdef"}))
	f.Add(gone(held + "\n"))
	f.Add(gone("../../beside\n"))
	f.Add(gone(strings.Repeat("..", 32) + "\n"))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "../beside"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeSymlink, Name: "blobs", Linkname: ".."}, tar.Header{Typeflag: tar.TypeReg, Name: "blobs/beside"}))
	f.Add([]byte("not an archive"))

	f.Fuzz(func(t *testing.T, data []byte) {
		var claimed int64
		for tr := tar.NewReader(bytes.NewReader(data)); ; {
			hdr, err := tr.Next()
			if err != nil {
				break
			}
			if claimed += hdr.Size; hdr.Size < 0 || claimed > maxFuzzedBytes {
				return
			}
		}
		parent := t.TempDir()
		dir := filepath.Join(parent, "data")
		if err := os.MkdirAll(filepath.Join(dir, "blobs", "ab"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{filepath.Join(parent, "beside"), filepath.Join(dir, "kazari.db"), filepath.Join(dir, "blobs", "ab", held)} {
			if err := os.WriteFile(name, []byte("before"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_, _ = backup.Update(bytes.NewReader(data), dir)

		beside, err := os.ReadDir(parent)
		if err != nil || len(beside) != 2 {
			t.Errorf("Update left %v beside the directory (%v), want the directory and the file that was there", beside, err)
		}
		if got, err := os.ReadFile(filepath.Join(parent, "beside")); err != nil || string(got) != "before" {
			t.Errorf("the file beside the directory = %q, %v after Update", got, err)
		}
		werr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if mode := info.Mode(); !(mode.IsDir() || mode.IsRegular()) || mode.Perm()&0o077 != 0 {
				t.Errorf("Update made %s with mode %v, want a file or directory of its owner alone", p, mode)
			}
			return nil
		})
		if werr != nil {
			t.Errorf("walking what Update made: %v", werr)
		}
	})
}

func FuzzParseVariables(f *testing.F) {
	for _, s := range []string{
		string(backup.FormatVariables([]string{"KAZARI_X", "TOKEN"}, []string{"PORT"})),
		"B\nA\nB\n", "# c\n\n", "A=1\n", "\x00", "_\n9\n", "A default\nA\n", "A default x\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		names, defaults, err := backup.ParseVariables(data)
		if err != nil {
			return
		}
		for _, d := range defaults {
			if slices.Contains(names, d) {
				t.Errorf("ParseVariables(%q) lists %s both with and without a default", data, d)
			}
		}
		again, againDefaults, err := backup.ParseVariables(backup.FormatVariables(names, defaults))
		if err != nil || !slices.Equal(names, again) || !slices.Equal(defaults, againDefaults) {
			t.Errorf("ParseVariables(FormatVariables(%q, %q)) = %q, %q, %v; want the same names", names, defaults, again, againDefaults, err)
		}
	})
}

// Whatever the archive, VerifyArchive returns, leaves nothing behind and reads no file outside its own.
func FuzzVerifyArchive(f *testing.F) {
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "kazari.db"}, tar.Header{Typeflag: tar.TypeReg, Name: "blobs/ab/abcdef"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "config/variables"}, tar.Header{Typeflag: tar.TypeReg, Name: "kazari.db"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeReg, Name: "../kazari.db"}))
	f.Add(archiveOf(f, tar.Header{Typeflag: tar.TypeDir, Name: "blobs/"}, tar.Header{Typeflag: tar.TypeReg, Name: "blobs/../../x"}))
	f.Add([]byte("not an archive"))
	f.Fuzz(func(t *testing.T, data []byte) {
		var claimed int64
		for tr := tar.NewReader(bytes.NewReader(data)); ; {
			hdr, err := tr.Next()
			if err != nil {
				break
			}
			if claimed += hdr.Size; hdr.Size < 0 || claimed > maxFuzzedBytes {
				return
			}
		}
		tmp := t.TempDir()
		opts := backup.VerifyOptions{Referenced: artifact.ReferencedBlobs, TempDir: tmp}
		_, _ = backup.VerifyArchive(t.Context(), bytes.NewReader(data), opts)
		if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
			t.Errorf("VerifyArchive(%q) left %v in its temporary directory, %v", data, left, err)
		}
	})
}
