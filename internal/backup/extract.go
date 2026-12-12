package backup

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var ErrUnsafeEntry = errors.New("backup: unsafe archive entry")

var ErrNotEmpty = errors.New("backup: the directory is not empty")

// Extract unpacks an archive from Write into dir, which must be empty or absent
// (ErrNotEmpty), with files readable by their owner alone: the database holds every
// credential hash. An entry that is not a plain file or directory inside dir fails
// with ErrUnsafeEntry. After an error dir holds the blobs that arrived whole and no
// database, so it is no backup to restore or update.
func Extract(r io.Reader, dir string) error {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("backup: extract: %w", err)
	case len(entries) > 0:
		return fmt.Errorf("%w: %s", ErrNotEmpty, dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("backup: extract: %w", err)
	}
	// os.Root refuses names leaving dir, through symlinks too.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("backup: extract: %w", err)
	}
	defer root.Close()

	st := staging{root: root}
	err = unpack(r, root, func(name string, body io.Reader) error {
		_, err := st.file(name, body)
		return err
	})
	if err != nil {
		st.discard()
		return err
	}
	// The blobs are on the disk before the database that refers to them takes its name.
	if err := syncDirs(dir); err != nil {
		st.discard()
		return fmt.Errorf("backup: extract: %w", err)
	}
	if err := st.finish(); err != nil {
		return fmt.Errorf("backup: extract: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("backup: extract: %w", err)
	}
	return nil
}

// partSuffix marks a file that is still being written; with its leading dot
// WriteHeld, Restore and the blob store pass over one that a stopped run left.
const partSuffix = ".part"

func isPart(base string) bool {
	return strings.HasPrefix(base, ".") && strings.HasSuffix(base, partSuffix)
}

func partOf(name string) string {
	return filepath.Join(filepath.Dir(name), "."+filepath.Base(name)+partSuffix)
}

// staging gives a file of an archive its name once it is whole, and the files
// directly in the directory, the database among them, theirs only once the archive
// has been read to its end: a blob under its name is never cut short, and a
// directory with a database holds everything the database refers to.
type staging struct {
	root *os.Root
	// replace lets a file take the place of one the directory holds.
	replace bool
	// In the archive's order: the database comes first.
	last []string
}

func (s *staging) file(name string, body io.Reader) (int64, error) {
	flag := os.O_EXCL
	if s.replace {
		flag = os.O_TRUNC
	}
	part := partOf(name)
	n, err := writeFile(s.root, part, body, flag)
	if err != nil {
		return n, err
	}
	if filepath.Dir(name) == "." {
		s.last = append(s.last, name)
		return n, nil
	}
	if err := s.rename(part, name); err != nil {
		_ = s.root.Remove(part)
		return n, err
	}
	return n, nil
}

func (s *staging) rename(part, name string) error {
	if !s.replace {
		if _, err := s.root.Lstat(name); err == nil {
			return &fs.PathError{Op: "rename", Path: name, Err: fs.ErrExist}
		}
	}
	return s.root.Rename(part, name)
}

func (s *staging) finish() error {
	for i, name := range s.last {
		if err := s.rename(partOf(name), name); err != nil {
			s.last = s.last[i:]
			s.discard()
			return err
		}
	}
	return nil
}

// discard removes what an error left that is not for a restore to copy.
func (s *staging) discard() {
	for _, name := range s.last {
		_ = s.root.Remove(partOf(name))
	}
}

// zeroTail counts the zero bytes at the end of what was read from r.
type zeroTail struct {
	r io.Reader
	n int
}

func (z *zeroTail) Read(p []byte) (int, error) {
	n, err := z.r.Read(p)
	i := n
	for i > 0 && p[i-1] == 0 {
		i--
	}
	if i > 0 {
		z.n = 0
	}
	z.n += n - i
	return n, err
}

// endSize is the two empty blocks that end a tar archive.
const endSize = 2 * 512

// unpack calls file, which reads the whole body, for each regular file of the
// archive in r, with its name inside root, and makes the directories.
func unpack(r io.Reader, root *os.Root, file func(name string, body io.Reader) error) error {
	in := &zeroTail{r: r}
	tr := tar.NewReader(in)
	for {
		in.n = 0
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			// archive/tar takes a stream that stops between two entries for a whole
			// archive. Only the end Write gives its archive tells the two apart:
			// short of it, Next read at most an entry's padding and one block.
			if in.n < endSize {
				return fmt.Errorf("backup: extract: %w", io.ErrUnexpectedEOF)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("backup: extract: %w", err)
		}
		name := filepath.FromSlash(hdr.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("%w: %q leads outside the directory", ErrUnsafeEntry, hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o700); err != nil {
				return fmt.Errorf("backup: extract %s: %w", hdr.Name, err)
			}
		case tar.TypeReg:
			if err := file(filepath.Clean(name), tr); err != nil {
				return fmt.Errorf("backup: extract %s: %w", hdr.Name, err)
			}
		default:
			return fmt.Errorf("%w: %q is neither a file nor a directory", ErrUnsafeEntry, hdr.Name)
		}
	}
}

// writeFile writes r to name for its owner alone; flag is os.O_EXCL for a file that
// must be new, os.O_TRUNC to replace one. A file it could not write whole is removed.
func writeFile(root *os.Root, name string, r io.Reader, flag int) (int64, error) {
	if parent := filepath.Dir(name); parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return 0, err
		}
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|flag, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, r)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(name)
	}
	return n, err
}
