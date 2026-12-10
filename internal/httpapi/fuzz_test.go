package httpapi_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/httpapi"
)

type archived struct {
	name string
	typ  byte // of a tar entry; a zip entry whose name ends in "/" is a directory
	body string
}

var archivedSeeds = [][]archived{
	{{"index.html", tar.TypeReg, "<h1>hi</h1>"}, {"./a/b.css", tar.TypeReg, "b{}"}, {"assets/", tar.TypeDir, ""}},
	{{"link", tar.TypeSymlink, ""}, {"index.html", tar.TypeReg, strings.Repeat("hi ", 400)}},
	{{"../escape", tar.TypeReg, "x"}, {"/abs", tar.TypeReg, "y"}, {"././x", tar.TypeReg, ""}, {strings.Repeat("n", 1100), tar.TypeReg, ""}},
	{},
}

func zipOf(tb testing.TB, entries []archived) []byte {
	tb.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := io.WriteString(w, e.body); err != nil {
			tb.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

func tarOf(tb testing.TB, entries []archived) []byte {
	tb.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Size: int64(len(e.body)), Linkname: "target"}
		if err := tw.WriteHeader(hdr); err != nil {
			tb.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.body); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

func gzipOf(tb testing.TB, data []byte) []byte {
	tb.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		tb.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

func pathError(p string) string {
	switch {
	case p == "":
		return "an empty name"
	case strings.HasPrefix(p, "./"):
		return "a name that starts with ./"
	case len(p) > artifact.PathMaxBytes:
		return "a name longer than a path can be"
	}
	return ""
}

func FuzzReadZip(f *testing.F) {
	for _, entries := range archivedSeeds {
		f.Add(zipOf(f, entries))
	}
	whole := zipOf(f, archivedSeeds[0])
	f.Add(whole[:len(whole)-10])
	f.Add([]byte("PK\x03\x04 not a zip"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		const maxFiles, maxRead = 20, 1 << 20
		files, err := httpapi.ReadZip(bytes.NewReader(data), int64(len(data)), maxFiles)
		if err != nil {
			if artifact.CodeOf(err) == "" || files != nil {
				t.Errorf("ReadZip(%q) = %d files, %v, want none and an error with a code", data, len(files), err)
			}
			return
		}
		if len(files) > maxFiles {
			t.Errorf("ReadZip(%q) = %d files, want at most %d", data, len(files), maxFiles)
		}
		for _, file := range files {
			if why := pathError(file.Path); why != "" {
				t.Errorf("ReadZip(%q) has the file %q, %s", data, file.Path, why)
			}
			// A deflated entry may hold a thousand times its size.
			if _, err := io.Copy(io.Discard, io.LimitReader(file.Content, maxRead)); err != nil && artifact.CodeOf(err) == "" {
				t.Errorf("ReadZip(%q): reading %q = %v, want an error with a code", data, file.Path, err)
			}
		}
	})
}

// zip64Of gives a zip without a comment the zip64 end record and locator a writer adds from 65535 entries on.
func zip64Of(raw []byte) []byte {
	le := binary.LittleEndian
	endAt := len(raw) - httpapi.ZipEndBytes
	end := raw[endAt:]
	out := bytes.Clone(raw[:endAt])
	out = le.AppendUint32(out, 0x06064b50)                  // zip64 end of central directory
	out = le.AppendUint64(out, 44)                          // bytes of the record after this field
	out = le.AppendUint32(out, 45<<16|45)                   // version made by and needed
	out = le.AppendUint64(out, 0)                           // disk numbers
	out = le.AppendUint64(out, uint64(le.Uint16(end[8:])))  // records on this disk
	out = le.AppendUint64(out, uint64(le.Uint16(end[10:]))) // records
	out = le.AppendUint64(out, uint64(le.Uint32(end[12:]))) // directory size
	out = le.AppendUint64(out, uint64(le.Uint32(end[16:]))) // directory offset
	out = le.AppendUint32(out, 0x07064b50)                  // zip64 locator
	out = le.AppendUint32(out, 0)                           // disk of the zip64 end record
	out = le.AppendUint64(out, uint64(endAt))               // its offset
	out = le.AppendUint32(out, 1)                           // disks
	out = append(out, end[:8]...)
	out = le.AppendUint32(out, 0xffffffff) // both record counts
	out = le.AppendUint32(out, 0xffffffff) // directory size
	out = le.AppendUint32(out, 0xffffffff) // directory offset
	return le.AppendUint16(out, 0)         // comment length
}

// The reader is the reference: it parses the records it lists whatever the end
// record says of them, from the declared offset or from where the declared size
// puts them, so the span must start at the first record listed.
func FuzzZipDirectory(f *testing.F) {
	for _, entries := range archivedSeeds {
		f.Add(zipOf(f, entries))
	}
	whole := zipOf(f, archivedSeeds[0])
	f.Add(whole[:len(whole)-10])
	f.Add(zip64Of(whole))
	commented := bytes.Clone(whole)
	binary.LittleEndian.PutUint16(commented[len(commented)-2:], 7)
	f.Add(append(commented, "comment and more"...))
	f.Add(append([]byte("PK something else first"), whole...))
	understated := bytes.Clone(whole)
	dirBytes := understated[len(understated)-httpapi.ZipEndBytes+12:]
	binary.LittleEndian.PutUint32(dirBytes, binary.LittleEndian.Uint32(dirBytes)-uint32(httpapi.ZipRecordBytes+len(archivedSeeds[0][0].name)))
	f.Add(understated)
	f.Add([]byte("PK\x05\x06 not a zip"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		size := int64(len(data))
		records, span, err := httpapi.ZipDirectory(bytes.NewReader(data), size)
		zr, _ := zip.NewReader(bytes.NewReader(data), size)
		if err != nil {
			if zr != nil {
				t.Errorf("ZipDirectory(%q) = %v, want no error: zip.NewReader lists %d records", data, err, len(zr.File))
			}
			return
		}
		if span <= 0 || span > size {
			t.Errorf("ZipDirectory(%q) spans %d bytes, want 1 to %d", data, span, size)
			return
		}
		if zr == nil {
			return
		}
		if len(zr.File) > 0 {
			first := zr.File[0]
			want := "PK\x01\x02" + first.Name + string(first.Extra) + first.Comment
			got := data[size-span:]
			if len(got) >= httpapi.ZipRecordBytes {
				got = append(got[:4:4], got[httpapi.ZipRecordBytes:]...)
			}
			if !bytes.HasPrefix(got, []byte(want)) {
				t.Errorf("ZipDirectory(%q) spans %d bytes, want the span to start at the first record zip.NewReader lists, %q",
					data, span, first.Name)
			}
		}
		var parsed int64
		for _, file := range zr.File {
			parsed += httpapi.ZipRecordBytes + int64(len(file.Name)+len(file.Extra)+len(file.Comment))
		}
		if parsed > span {
			t.Errorf("ZipDirectory(%q) spans %d bytes, want at least the %d of the %d records zip.NewReader lists",
				data, span, parsed, len(zr.File))
		}
		if uint16(records) != uint16(len(zr.File)) {
			t.Errorf("ZipDirectory(%q) = %d records, want the %d zip.NewReader lists in their low 16 bits", data, records, len(zr.File))
		}
	})
}

func FuzzReadBundle(f *testing.F) {
	for _, entries := range archivedSeeds {
		f.Add(tarOf(f, entries), false)
	}
	whole := tarOf(f, archivedSeeds[0])
	f.Add(whole[:len(whole)/3], false)
	f.Add(gzipOf(f, whole), true)
	f.Add(gzipOf(f, whole)[:40], true)
	f.Add([]byte("\x1f\x8b not gzip"), true)
	f.Add([]byte{}, true)

	f.Fuzz(func(t *testing.T, data []byte, compressed bool) {
		const limit = 64 << 10
		// Mutated compressed bytes mostly fail the checksum, so recompress to reach the tar reader.
		if !compressed {
			data = gzipOf(t, data)
		}
		dir := t.TempDir()
		files, closeBundle, err := httpapi.ReadBundle(bytes.NewReader(data), dir, limit)
		if err != nil {
			if artifact.CodeOf(err) == "" || files != nil {
				t.Errorf("ReadBundle(%q) = %d files, %v, want none and an error with a code", data, len(files), err)
			}
		} else {
			var total int64
			for _, file := range files {
				if why := pathError(file.Path); why != "" {
					t.Errorf("ReadBundle(%q) has the file %q, %s", data, file.Path, why)
				}
				n, err := io.Copy(io.Discard, file.Content)
				if err != nil {
					t.Errorf("ReadBundle(%q): reading %q = %v", data, file.Path, err)
				}
				total += n
			}
			if total > limit {
				t.Errorf("ReadBundle(%q) holds %d bytes, want at most %d", data, total, limit)
			}
			if err := closeBundle(); err != nil {
				t.Errorf("ReadBundle(%q): closing = %v", data, err)
			}
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
			t.Errorf("ReadBundle(%q) left %v in its directory (%v), want nothing", data, left, err)
		}
	})
}
