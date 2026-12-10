package httpapi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
)

type tarEntry struct {
	name string
	typ  byte
	body string
}

func gzipTar(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Size: int64(len(e.body))}
		if e.typ != tar.TypeReg {
			hdr.Size = 0
			hdr.Linkname = "target"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func many(n int, typ byte) []tarEntry {
	out := make([]tarEntry, n)
	for i := range out {
		out[i] = tarEntry{name: fmt.Sprintf("f%d", i), typ: typ}
	}
	return out
}

// Header blocks count against the cap.
func TestReadBundleEntryCap(t *testing.T) {
	const limit = 64 << 10
	tests := []struct {
		name    string
		entries []tarEntry
		files   int
		tooBig  bool
	}{
		{"small bundle", []tarEntry{{"index.html", tar.TypeReg, "hi"}, {"./a/b.css", tar.TypeReg, "x"}}, 2, false},
		{"skipped links still parse", []tarEntry{{"l", tar.TypeSymlink, ""}, {"index.html", tar.TypeReg, "hi"}}, 1, false},
		{"many empty files", many(1000, tar.TypeReg), 0, true},
		{"many skipped symlinks", many(1000, tar.TypeSymlink), 0, true},
		{"many hard links", many(1000, tar.TypeLink), 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := gzipTar(t, tt.entries)
			b, err := readBundle(bytes.NewReader(raw), t.TempDir(), limit)
			if tt.tooBig {
				if !errors.Is(err, artifact.ErrTooLarge) {
					t.Fatalf("readBundle err = %v, want too_large", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			if len(b.files) != tt.files {
				t.Errorf("files = %d, want %d", len(b.files), tt.files)
			}
		})
	}
}

func gzipStream(t *testing.T, write func(tw *tar.Writer) error, trailer int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := write(tw); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(make([]byte, trailer)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func regular(tw *tar.Writer, name string, body []byte, format tar.Format) error {
	hdr := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body)), Format: format}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(body)
	return err
}

// The cap counts every byte tar.Reader reads inside Next, and anything after the archive.
func TestReadBundleCapsWholeStream(t *testing.T) {
	const limit = 64 << 10
	longName := strings.Repeat("a", 2*limit)
	tests := []struct {
		name    string
		write   func(tw *tar.Writer) error
		trailer int
		want    error // nil: accepted
		files   int
	}{
		{"fits", func(tw *tar.Writer) error {
			return regular(tw, "index.html", make([]byte, 60<<10), tar.FormatUSTAR)
		}, 0, nil, 1},
		{"file body over the cap", func(tw *tar.Writer) error {
			return regular(tw, "index.html", make([]byte, limit), tar.FormatUSTAR)
		}, 0, artifact.ErrTooLarge, 0},
		{"PAX long name", func(tw *tar.Writer) error {
			return regular(tw, longName, []byte("x"), tar.FormatPAX)
		}, 0, artifact.ErrTooLarge, 0},
		{"GNU long name", func(tw *tar.Writer) error {
			return regular(tw, longName, []byte("x"), tar.FormatGNU)
		}, 0, artifact.ErrTooLarge, 0},
		{"data of a skipped entry", func(tw *tar.Writer) error {
			if err := tw.WriteHeader(&tar.Header{Name: "x", Typeflag: tar.TypeCont, Mode: 0o644, Size: 1 << 20}); err != nil {
				return err
			}
			if _, err := tw.Write(make([]byte, 1<<20)); err != nil {
				return err
			}
			return regular(tw, "index.html", []byte("hi"), tar.FormatUSTAR)
		}, 0, artifact.ErrTooLarge, 0},
		{"data after the archive", func(tw *tar.Writer) error {
			return regular(tw, "index.html", []byte("hi"), tar.FormatUSTAR)
		}, 1 << 20, artifact.ErrTooLarge, 0},
		{"name at the path limit", func(tw *tar.Writer) error {
			return regular(tw, strings.Repeat("n", artifact.PathMaxBytes), []byte("x"), tar.FormatPAX)
		}, 0, nil, 1},
		{"name over the path limit", func(tw *tar.Writer) error {
			return regular(tw, strings.Repeat("n", artifact.PathMaxBytes+1), []byte("x"), tar.FormatPAX)
		}, 0, artifact.ErrInvalidPath, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := gzipStream(t, tt.write, tt.trailer)
			b, err := readBundle(bytes.NewReader(raw), t.TempDir(), limit)
			if tt.want != nil {
				if !errors.Is(err, tt.want) {
					t.Fatalf("readBundle err = %v, want %v", err, tt.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			if len(b.files) != tt.files {
				t.Errorf("files = %d, want %d", len(b.files), tt.files)
			}
		})
	}
}

func TestRemoveStaleSpills(t *testing.T) {
	dir := t.TempDir()
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	for name, mtime := range map[string]time.Time{
		spillPrefix + "old":  cutoff.Add(-time.Minute),
		spillPrefix + "new":  cutoff.Add(time.Minute),
		"someone-elses-file": cutoff.Add(-time.Hour),
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, spillPrefix+"dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	n, err := RemoveStaleSpills(dir, cutoff)
	if err != nil || n != 1 {
		t.Fatalf("RemoveStaleSpills = %d, %v; want 1, nil", n, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	want := []string{spillPrefix + "dir", spillPrefix + "new", "someone-elses-file"}
	if !slices.Equal(left, want) {
		t.Fatalf("left %v, want %v", left, want)
	}
	if n, err := RemoveStaleSpills(filepath.Join(dir, "missing"), cutoff); err != nil || n != 0 {
		t.Fatalf("missing directory: %d, %v", n, err)
	}
}

// archive/tar fills sparse holes itself and a truncated stream stops early; the declared size is refused before any copy.
func TestReadBundleChargesDeclaredSize(t *testing.T) {
	const limit = 64 << 10
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: "index.html", Typeflag: tar.TypeReg, Mode: 0o644, Size: limit + 1}); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := readBundle(bytes.NewReader(buf.Bytes()), t.TempDir(), limit)
	if !errors.Is(err, artifact.ErrTooLarge) {
		t.Fatalf("readBundle err = %v, want too_large", err)
	}
}

type zipFile struct {
	name string
	body string
	mode os.FileMode // 0 means a regular file
}

func zipArchive(t *testing.T, files []zipFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		hdr := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		if f.mode != 0 {
			hdr.SetMode(f.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readAllZip(t *testing.T, raw []byte, maxFiles int) (map[string]string, error) {
	t.Helper()
	files, err := readZip(bytes.NewReader(raw), int64(len(raw)), maxFiles)
	if err != nil {
		return nil, err
	}
	got := map[string]string{}
	for _, f := range files {
		b, err := io.ReadAll(f.Content)
		if err != nil {
			return nil, err
		}
		got[f.Path] = string(b)
	}
	return got, nil
}

func TestReadZip(t *testing.T) {
	raw := zipArchive(t, []zipFile{
		{name: "./index.html", body: "<h1>hi</h1>"},
		{name: "assets/", mode: os.ModeDir | 0o755},
		{name: "assets/app.js", body: "js"},
		{name: "link", body: "index.html", mode: os.ModeSymlink | 0o777},
		{name: "../escape", body: "kept for the path check"},
	})
	got, err := readAllZip(t, raw, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"index.html": "<h1>hi</h1>", "assets/app.js": "js", "../escape": "kept for the path check"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("readZip (-want +got):\n%s", diff)
	}

	if _, err := readAllZip(t, raw, 2); !errors.Is(err, artifact.ErrTooManyFiles) {
		t.Errorf("maxFiles: err = %v, want too_many_files", err)
	}
	long := zipArchive(t, []zipFile{{name: strings.Repeat("n", artifact.PathMaxBytes+1), body: "x"}})
	if _, err := readAllZip(t, long, 100); !errors.Is(err, artifact.ErrInvalidPath) {
		t.Errorf("long name: err = %v, want invalid_path", err)
	}
	if _, err := readAllZip(t, []byte("PK not really a zip"), 100); !errors.Is(err, artifact.ErrInvalidArgument) {
		t.Errorf("not a zip: err = %v, want invalid_argument", err)
	}
}

func TestReadZipCorruptEntry(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "a.txt", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	const body = "stored without compression"
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	raw[bytes.Index(raw, []byte(body))] ^= 0xff
	_, err = readAllZip(t, raw, 100)
	if !errors.Is(err, artifact.ErrInvalidArgument) || !strings.Contains(err.Error(), "a.txt") {
		t.Fatalf("err = %v, want invalid_argument naming the entry", err)
	}
}

// sharedRecord is one central directory record; compressed, when set, replaces the shared stream's size via a zip64 extra.
type sharedRecord struct {
	name       string
	compressed uint64
}

// sharedZip builds what zip.Writer cannot: one deflate stream that inflates to nothing, and records that all point at its header.
func sharedZip(t *testing.T, streamBytes, pad int, records []sharedRecord) []byte {
	t.Helper()
	const finalBlock = 2
	emptyBlock := []byte{0x00, 0x00, 0x00, 0xff, 0xff}
	if streamBytes < finalBlock || (streamBytes-finalBlock)%len(emptyBlock) != 0 {
		t.Fatalf("stream of %d bytes cannot be built from empty blocks", streamBytes)
	}
	stream := append(bytes.Repeat(emptyBlock, (streamBytes-finalBlock)/len(emptyBlock)), 0x03, 0x00)

	le := binary.LittleEndian
	raw := le.AppendUint32(nil, 0x04034b50)         // local file header
	raw = le.AppendUint16(raw, 20)                  // version needed
	raw = le.AppendUint16(raw, 0)                   // flags
	raw = le.AppendUint16(raw, zip.Deflate)         // method
	raw = le.AppendUint32(raw, 0)                   // time and date
	raw = le.AppendUint32(raw, 0)                   // CRC-32
	raw = le.AppendUint32(raw, uint32(len(stream))) // compressed size
	raw = le.AppendUint32(raw, 0)                   // uncompressed size
	raw = le.AppendUint16(raw, 1)                   // name length
	raw = le.AppendUint16(raw, 0)                   // extra length
	raw = append(append(raw, 'a'), stream...)
	raw = append(raw, make([]byte, pad)...)

	dirAt := len(raw)
	for _, r := range records {
		size, extra := uint32(len(stream)), []byte(nil)
		if r.compressed != 0 {
			size = 0xffffffff
			extra = le.AppendUint64(le.AppendUint16(le.AppendUint16(nil, 0x0001), 8), r.compressed)
		}
		raw = le.AppendUint32(raw, 0x02014b50)          // central directory header
		raw = le.AppendUint16(raw, 45)                  // version made by
		raw = le.AppendUint16(raw, 45)                  // version needed
		raw = le.AppendUint16(raw, 0)                   // flags
		raw = le.AppendUint16(raw, zip.Deflate)         // method
		raw = le.AppendUint32(raw, 0)                   // time and date
		raw = le.AppendUint32(raw, 0)                   // CRC-32
		raw = le.AppendUint32(raw, size)                // compressed size
		raw = le.AppendUint32(raw, 0)                   // uncompressed size
		raw = le.AppendUint16(raw, uint16(len(r.name))) // name length
		raw = le.AppendUint16(raw, uint16(len(extra)))  // extra length
		raw = le.AppendUint16(raw, 0)                   // comment length
		raw = le.AppendUint32(raw, 0)                   // disk and internal attributes
		raw = le.AppendUint32(raw, 0)                   // external attributes
		raw = le.AppendUint32(raw, 0)                   // local header offset
		raw = append(append(raw, r.name...), extra...)
	}
	dirBytes := len(raw) - dirAt
	raw = le.AppendUint32(raw, 0x06054b50) // end of central directory
	raw = le.AppendUint32(raw, 0)          // disk numbers
	raw = le.AppendUint16(raw, uint16(len(records)))
	raw = le.AppendUint16(raw, uint16(len(records)))
	raw = le.AppendUint32(raw, uint32(dirBytes))
	raw = le.AppendUint32(raw, uint32(dirAt))
	return le.AppendUint16(raw, 0) // comment length
}

func sharedRecords(n int) []sharedRecord {
	records := make([]sharedRecord, n)
	for i := range records {
		records[i].name = fmt.Sprintf("f%04d", i)
	}
	return records
}

type countingReaderAt struct {
	r *bytes.Reader
	n int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// Overlapping entries would inflate the same bytes once each, a cost the output budget never sees.
func TestReadZipRejectsOverlappingEntries(t *testing.T) {
	const stream = 4097 // 819 empty blocks and the final one
	wrapping := []sharedRecord{
		{name: "a"},
		{name: "dir/", compressed: ^uint64(stream) + 1},
		{name: "b"},
	}
	tests := []struct {
		name    string
		records []sharedRecord
	}{
		{"two records share one header", sharedRecords(2)},
		{"many records share one header", sharedRecords(64)},
		{"a skipped record wraps the sum", wrapping},
		{"a size past the end of the archive", []sharedRecord{{name: "a", compressed: 1 << 40}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readAllZip(t, sharedZip(t, stream, 0, tt.records), 100)
			if !errors.Is(err, artifact.ErrInvalidArgument) || !strings.Contains(err.Error(), "overlap") {
				t.Fatalf("readZip listed %d files, err = %v, want invalid_argument about overlap", len(got), err)
			}
		})
	}
}

func TestReadZipInflateInputBoundedByArchive(t *testing.T) {
	const (
		stream      = 64002 // 12800 empty blocks and the final one
		localHeader = 30
	)
	tests := []struct {
		name         string
		stream, pad  int
		records      int
		wantRejected bool
	}{
		{name: "one record", stream: stream, records: 1},
		{name: "records repeat the stream", stream: stream, records: 64, wantRejected: true},
		{name: "records that fit the archive", stream: 1002, pad: 8192, records: 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := sharedZip(t, tt.stream, tt.pad, sharedRecords(tt.records))
			ra := &countingReaderAt{r: bytes.NewReader(raw)}
			files, err := readZip(ra, int64(len(raw)), 100)
			if tt.wantRejected != (err != nil) {
				if err == nil {
					drained := drainZip(t, ra, files)
					t.Fatalf("readZip accepted %d records; draining them read %d bytes of a %d-byte archive, %.1f times over",
						len(files), drained, len(raw), float64(drained)/float64(len(raw)))
				}
				t.Fatalf("readZip: %v", err)
			}
			if err != nil {
				return
			}
			if drained, limit := drainZip(t, ra, files), int64(len(raw)+tt.records*localHeader); drained > limit {
				t.Errorf("draining %d entries read %d bytes, limit %d", len(files), drained, limit)
			}
		})
	}
}

func drainZip(t *testing.T, ra *countingReaderAt, files []artifact.FileInput) int64 {
	t.Helper()
	ra.n = 0
	for _, f := range files {
		n, err := io.Copy(io.Discard, f.Content)
		if err != nil {
			t.Fatalf("%s: %v", f.Path, err)
		}
		if n != 0 {
			t.Fatalf("%s: inflated to %d bytes, want none", f.Path, n)
		}
	}
	return ra.n
}

func TestReadZipKeepsOrdinaryArchives(t *testing.T) {
	raw := zipArchive(t, []zipFile{
		{name: "empty-1"},
		{name: "empty-2"},
		{name: "assets/", mode: os.ModeDir | 0o755},
		{name: "assets/random.bin", body: "incompressible \x8f\x13\xd2\x7a\x01\xe6"},
		{name: "link", body: "assets/random.bin", mode: os.ModeSymlink | 0o777},
		{name: "index.html", body: strings.Repeat("<p>hi</p>", 1000)},
	})
	got, err := readAllZip(t, raw, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"empty-1":           "",
		"empty-2":           "",
		"assets/random.bin": "incompressible \x8f\x13\xd2\x7a\x01\xe6",
		"index.html":        strings.Repeat("<p>hi</p>", 1000),
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("readZip (-want +got):\n%s", diff)
	}
}

// namedZip is written by archive/zip: files, then directories, every name nameBytes long, and an archive comment.
func namedZip(t *testing.T, files, dirs, nameBytes, commentBytes int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := range files + dirs {
		name := fmt.Sprintf("%0*d", nameBytes, i)
		if i >= files {
			name = name[1:] + "/"
		}
		if _, err := zw.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.SetComment(strings.Repeat("c", commentBytes)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// directoryOnlyZip is central directory records without a name and the end record: the smallest archive per record.
func directoryOnlyZip(records int) []byte {
	le := binary.LittleEndian
	raw := bytes.Repeat(le.AppendUint32(make([]byte, 0, zipRecordBytes), 0x02014b50)[:zipRecordBytes], records)
	end := le.AppendUint32(make([]byte, 0, zipEndBytes), 0x06054b50)[:zipEndBytes]
	le.PutUint16(end[8:], uint16(records))
	le.PutUint16(end[10:], uint16(records))
	le.PutUint32(end[12:], uint32(len(raw)))
	return append(raw, end...)
}

func TestReadZipDirectoryLimit(t *testing.T) {
	const (
		maxFiles   = 20
		commentMax = 1<<16 - 1
		// From 65535 records on a writer adds the zip64 end records.
		zip64Dirs     = 1<<16 - 1
		zip64MaxFiles = 1562
		endReads      = zipEndSearch + zip64EndBytes + zip64LocatorBytes + zipRecordBytes
	)
	zip64Comment := int(zipDirectoryLimit(zip64MaxFiles)) - zip64Dirs*(zipRecordBytes+len("65534/")) -
		zip64EndBytes - zip64LocatorBytes - zipEndBytes
	le := binary.LittleEndian
	declaresMore := directoryOnlyZip(10)
	le.PutUint16(declaresMore[len(declaresMore)-zipEndBytes+10:], 60000)
	understated := directoryOnlyZip(100_000)
	le.PutUint32(understated[len(understated)-zipEndBytes+12:], zipRecordBytes)

	tests := []struct {
		name     string
		raw      []byte
		maxFiles int
		want     int
		wantErr  error
	}{
		{name: "as many files as the limit", raw: namedZip(t, maxFiles, 0, 12, 0), maxFiles: maxFiles, want: maxFiles},
		{name: "a directory for every file", raw: namedZip(t, maxFiles, maxFiles, 12, 0), maxFiles: maxFiles, want: maxFiles},
		{
			name: "the longest names and comment, a directory for every file",
			raw:  namedZip(t, maxFiles, maxFiles, artifact.PathMaxBytes, commentMax), maxFiles: maxFiles, want: maxFiles,
		},
		{name: "zip64", raw: namedZip(t, 1<<16-1, 0, 6, 0), maxFiles: 1<<16 - 1, want: 1<<16 - 1},
		{name: "zip64 at the limit", raw: namedZip(t, 0, zip64Dirs, 6, zip64Comment), maxFiles: zip64MaxFiles},
		{name: "after a megabyte of something else", raw: append(make([]byte, 1<<20), namedZip(t, 3, 0, 12, 0)...), maxFiles: maxFiles, want: 3},
		{
			name: "one directory more than the longest names leave room for",
			raw:  namedZip(t, maxFiles, maxFiles+1, artifact.PathMaxBytes, commentMax), maxFiles: maxFiles, wantErr: artifact.ErrTooManyFiles,
		},
		{
			name: "zip64 a byte past the limit",
			raw:  namedZip(t, 0, zip64Dirs, 6, zip64Comment+1), maxFiles: zip64MaxFiles, wantErr: artifact.ErrTooManyFiles,
		},
		{name: "records without a name", raw: directoryOnlyZip(100_000), maxFiles: 2000, wantErr: artifact.ErrTooManyFiles},
		{name: "a declared size smaller than the directory", raw: understated, maxFiles: 2000, wantErr: artifact.ErrTooManyFiles},
		{name: "a declared count the directory has no room for", raw: declaresMore, maxFiles: 2, wantErr: artifact.ErrInvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ra := &countingReaderAt{r: bytes.NewReader(tt.raw)}
			files, err := readZip(ra, int64(len(tt.raw)), tt.maxFiles)
			if len(files) != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("readZip(%d bytes, maxFiles %d) = %d files, %v, want %d files, %v",
					len(tt.raw), tt.maxFiles, len(files), err, tt.want, tt.wantErr)
			}
			if tt.wantErr != nil && ra.n > endReads {
				t.Errorf("readZip(%d bytes, maxFiles %d) read %d bytes, want at most the %d of the end records and one directory record",
					len(tt.raw), tt.maxFiles, ra.n, endReads)
			}
		})
	}
}
