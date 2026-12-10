package backup_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/backup"
)

// write is a backup of in for a caller that holds dir's blobs.
func write(t *testing.T, s *backup.Service, dir string) ([]byte, backup.Summary) {
	t.Helper()
	var list bytes.Buffer
	if err := backup.WriteHeld(&list, dir); err != nil {
		t.Fatal(err)
	}
	held, err := backup.ReadHeld(&list)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	sum, err := s.Write(context.Background(), &archive, backup.WriteOptions{Held: held})
	if err != nil {
		t.Fatal(err)
	}
	return archive.Bytes(), sum
}

// bodyOf is where the content of an archive's entry starts, and its size.
func bodyOf(t *testing.T, archive []byte, name string) (start, size int) {
	t.Helper()
	r := bytes.NewReader(archive)
	for tr := tar.NewReader(r); ; {
		hdr, err := tr.Next()
		if err != nil {
			t.Fatalf("looking for %s in the archive: %v", name, err)
		}
		if hdr.Name == name {
			return len(archive) - r.Len(), int(hdr.Size)
		}
	}
}

func partsOf(tree map[string]string) []string {
	var out []string
	for name := range maps.Keys(tree) {
		if strings.HasSuffix(name, ".part") {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func blobsOf(tree map[string]string) []string {
	var out []string
	for name := range maps.Keys(tree) {
		if strings.HasPrefix(name, "blobs/") {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func TestUpdate(t *testing.T) {
	in := newInstance(t)
	s := in.service(backup.Options{})
	in.publish(t, "one", map[string]string{"index.html": "<h1>one</h1>", "shared.txt": "in both"})

	dir := filepath.Join(t.TempDir(), "backup")
	first, _ := write(t, s, dir)
	if _, err := backup.Update(bytes.NewReader(first), dir); err != nil {
		t.Fatalf("Update of a directory that does not exist: %v", err)
	}
	held := blobsOf(readTree(t, dir))
	if len(held) != 2 {
		t.Fatalf("the first backup holds %v, want the two blobs of the page", held)
	}

	in.publish(t, "two", map[string]string{"index.html": "<h1>two</h1>", "shared.txt": "in both"})
	// A blob the instance has since collected, and what a stopped run left.
	dropped := strings.Repeat("f", 64)
	writeTree(t, dir, map[string]string{"blobs/ff/" + dropped: "of a deleted page", "blobs/ff/.x.part": "half", ".kazari.db.part": "half"})

	archive, sum := write(t, s, dir)
	got := names(t, archive)
	if len(got) != 3 || got[0] != "kazari.db" || !strings.HasPrefix(got[1], "blobs/") || slices.Contains(held, got[1]) || got[2] != "gone" {
		t.Errorf("the archive for a caller with %v holds %v, want the database, the one new blob and the list of blobs gone", held, got)
	}
	if sum.Skipped != 2 || sum.Files != 2 {
		t.Errorf("Write = %+v, want 2 files written and 2 blobs skipped", sum)
	}
	before, err := os.ReadFile(filepath.Join(dir, "kazari.db"))
	if err != nil {
		t.Fatal(err)
	}

	// Cut short, the directory is the earlier backup still.
	inside := func(name string) int {
		start, size := bodyOf(t, archive, name)
		if size < 2 {
			t.Fatalf("%s holds %d bytes, too few to cut inside", name, size)
		}
		return start + size/2
	}
	gone, _ := bodyOf(t, archive, "gone")
	planted := []string{"blobs/ff/.x.part"}
	for _, cut := range []struct {
		name string
		at   int
	}{
		{"inside the database", inside("kazari.db")},
		{"inside the new blob", inside(got[1])},
		{"before the list of blobs gone", gone - 512},
		{"inside the list of blobs gone", inside("gone")},
		{"before its end", len(archive) - 1024},
		{"inside its end", len(archive) - 512},
	} {
		if _, err := backup.Update(bytes.NewReader(archive[:cut.at]), dir); err == nil {
			t.Errorf("Update of an archive cut %s = nil, want an error", cut.name)
		}
		tree := readTree(t, dir)
		if tree["kazari.db"] != string(before) || tree["blobs/ff/"+dropped] == "" {
			t.Errorf("an update cut %s replaced the database or removed a blob", cut.name)
		}
		if diff := cmp.Diff(planted, partsOf(tree)); diff != "" {
			t.Errorf("part files after an update cut %s (-want +got):\n%s", cut.name, diff)
		}
	}

	// A blob that cannot take its name.
	blocked := filepath.Join(dir, filepath.FromSlash(got[1]))
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Update(bytes.NewReader(archive), dir); err == nil {
		t.Error("Update with a directory where a blob goes = nil, want an error")
	}
	if diff := cmp.Diff(planted, partsOf(readTree(t, dir))); diff != "" {
		t.Errorf("part files after an update with a directory where a blob goes (-want +got):\n%s", diff)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}

	usum, err := backup.Update(bytes.NewReader(archive), dir)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if usum.Written != 2 || usum.Removed != 1 {
		t.Errorf("Update = %+v, want 2 files written and 1 removed", usum)
	}

	// What a whole backup into a new directory holds.
	whole := filepath.Join(t.TempDir(), "whole")
	full, _ := write(t, s, whole)
	if err := backup.Extract(bytes.NewReader(full), whole); err != nil {
		t.Fatal(err)
	}
	tree := readTree(t, dir)
	delete(tree, "blobs/ff/.x.part")
	if diff := cmp.Diff(readTree(t, whole), tree); diff != "" {
		t.Errorf("the updated directory against a whole backup (-want +got):\n%s", diff)
	}

	data := filepath.Join(t.TempDir(), "data")
	if _, err := backup.Restore(dir, data, backup.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	restored := open(t, data)
	if got := restored.read(t, "two", "index.html"); got != "<h1>two</h1>" {
		t.Errorf("the page published between the backups, restored = %q", got)
	}
	if got := restored.read(t, "one", "shared.txt"); got != "in both" {
		t.Errorf("a file the first backup brought, restored = %q", got)
	}
}

func TestUpdateRefusesUnsafeEntries(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"kazari.db": "db", "notes.txt": "kept"})
	for name, list := range map[string]string{"a path": "../notes.txt\n", "a short name": "abcd\n"} {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "gone", Size: int64(len(list)), Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(list)); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		_, err := backup.Update(&b, dir)
		if !errors.Is(err, backup.ErrUnsafeEntry) {
			t.Errorf("Update with %s in the list of blobs gone = %v, want ErrUnsafeEntry", name, err)
		}
	}
	if got := readTree(t, dir)["notes.txt"]; got != "kept" {
		t.Errorf("notes.txt = %q after the refused updates", got)
	}
}

func TestReadHeld(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("0b", 32)
	for _, tt := range []struct {
		name, in string
		want     int
		err      error
	}{
		{"nothing", "", 0, nil},
		{"blank lines", "\n\n", 0, nil},
		{"two", a + "\n" + b + "\n", 2, nil},
		{"no last newline, carriage returns", a + "\r\n" + b, 2, nil},
		{"one twice", a + "\n" + a + "\n", 1, nil},
		{"upper case", strings.ToUpper(a) + "\n", 0, backup.ErrHeld},
		{"too short", a[:63] + "\n", 0, backup.ErrHeld},
		{"not hex", strings.Repeat("g", 64) + "\n", 0, backup.ErrHeld},
		{"a path", "../../" + a[:58] + "\n", 0, backup.ErrHeld},
		{"one long line", strings.Repeat("a", 1<<17), 0, backup.ErrHeld},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, err := backup.ReadHeld(strings.NewReader(tt.in))
			if !errors.Is(err, tt.err) || h.Len() != tt.want {
				t.Errorf("ReadHeld(%q) = %d hashes, %v; want %d, %v", tt.in, h.Len(), err, tt.want, tt.err)
			}
		})
	}
	h, err := backup.ReadHeld(strings.NewReader(b + "\n" + a + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{a: true, b: true, strings.Repeat("c", 64): false, ".put-1": false} {
		if got := h.Holds(name); got != want {
			t.Errorf("Holds(%q) = %v, want %v", name, got, want)
		}
	}
}
