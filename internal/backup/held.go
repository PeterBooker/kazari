package backup

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/PeterBooker/kazari/internal/errcode"
)

// MaxHeld is how many blobs an update compares, 32 bytes of memory each while it
// runs.
const MaxHeld = 4 << 20

var (
	ErrHeld        = errcode.Text(errcode.InvalidArgument, "backup: the body is not a list of blob hashes, one a line")
	ErrTooManyHeld = errcode.Text(errcode.TooLarge, "backup: the list of held blobs is too long; take a full backup into a new directory")
)

// goneName is the archive entry that lists the held blobs the instance no longer
// has. No file of a data directory has that name.
const goneName = "gone"

type hash [sha256.Size]byte

func parseHash(s []byte) (hash, bool) {
	var h hash
	if len(s) != hex.EncodedLen(len(h)) || bytes.ContainsAny(s, "ABCDEF") {
		return h, false
	}
	_, err := hex.Decode(h[:], s)
	return h, err == nil
}

// Held is the set of blobs a caller's directory holds. A blob's name is the hash of
// its content, so Write leaves those out and names the ones the instance has
// dropped since.
type Held struct {
	hashes []hash
	kept   []bool
}

// ReadHeld reads what WriteHeld wrote: one hash a line. No hash at all is nil,
// which holds nothing.
func ReadHeld(r io.Reader) (*Held, error) {
	var h Held
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		sum, ok := parseHash(line)
		if !ok {
			return nil, ErrHeld
		}
		if len(h.hashes) == MaxHeld {
			return nil, ErrTooManyHeld
		}
		h.hashes = append(h.hashes, sum)
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, ErrHeld
		}
		return nil, fmt.Errorf("backup: read held blobs: %w", err)
	}
	if len(h.hashes) == 0 {
		return nil, nil
	}
	slices.SortFunc(h.hashes, func(a, b hash) int { return bytes.Compare(a[:], b[:]) })
	h.hashes = slices.Compact(h.hashes)
	h.kept = make([]bool, len(h.hashes))
	return &h, nil
}

// Len is how many blobs the caller holds.
func (h *Held) Len() int {
	if h == nil {
		return 0
	}
	return len(h.hashes)
}

// holds also notes that the instance still has the blob.
func (h *Held) holds(name string) bool {
	if h == nil {
		return false
	}
	sum, ok := parseHash([]byte(name))
	if !ok {
		return false
	}
	i, found := slices.BinarySearchFunc(h.hashes, sum, func(a, b hash) int { return bytes.Compare(a[:], b[:]) })
	if found {
		h.kept[i] = true
	}
	return found
}

// gone lists the held blobs holds was never asked about, one a line.
func (h *Held) gone() []byte {
	if h == nil {
		return nil
	}
	var b bytes.Buffer
	for i, sum := range h.hashes {
		if !h.kept[i] {
			b.WriteString(hex.EncodeToString(sum[:]))
			b.WriteByte('\n')
		}
	}
	return b.Bytes()
}

// WriteHeld lists the blobs of dir, a directory that Extract or Update wrote, for
// ReadHeld. A directory that is absent or holds no blobs lists nothing.
func WriteHeld(w io.Writer, dir string) error {
	err := filepath.WalkDir(filepath.Join(dir, "blobs"), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if _, ok := parseHash([]byte(d.Name())); !ok || !d.Type().IsRegular() {
			return nil
		}
		_, err = fmt.Fprintln(w, d.Name())
		return err
	})
	if err != nil {
		return fmt.Errorf("backup: list held blobs: %w", err)
	}
	return nil
}

// UpdateSummary is what Update changed in a directory.
type UpdateSummary struct {
	Written int   // files the archive brought
	Bytes   int64 // their content
	Removed int   // blobs the instance no longer has
}

// Update brings dir up to the archive Write answered a caller that sent dir's blobs
// as WriteOptions.Held: new files are added, the database and any certificate
// replaced, and the blobs the archive lists as gone removed. The database is
// replaced and blobs removed only once the archive has been read to its end, so
// after an error dir is still the earlier backup, with some blobs it does not need.
func Update(r io.Reader, dir string) (UpdateSummary, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return UpdateSummary{}, fmt.Errorf("backup: update: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return UpdateSummary{}, fmt.Errorf("backup: update: %w", err)
	}
	defer root.Close()

	var (
		sum     UpdateSummary
		gone    []byte
		carried = map[string]bool{}
	)
	st := staging{root: root, replace: true}
	err = unpack(r, root, func(name string, body io.Reader) error {
		if name == goneName {
			var err error
			gone, err = io.ReadAll(body)
			return err
		}
		if filepath.Dir(name) == carriedDir {
			carried[filepath.ToSlash(name)] = true
		}
		n, err := st.file(name, body)
		if err != nil {
			return err
		}
		sum.Written++
		sum.Bytes += n
		return nil
	})
	if err != nil {
		st.discard()
		return sum, fmt.Errorf("backup: update: %w", err)
	}
	if err := syncDirs(dir); err != nil {
		st.discard()
		return sum, fmt.Errorf("backup: update: %w", err)
	}
	if err := st.finish(); err != nil {
		return sum, fmt.Errorf("backup: update: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return sum, fmt.Errorf("backup: update: %w", err)
	}
	// What the server no longer carries, such as a configuration file it now runs without, goes too.
	for _, name := range []string{configEntry, variablesName} {
		if carried[name] {
			continue
		}
		if err := root.Remove(filepath.FromSlash(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return sum, fmt.Errorf("backup: update: %w", err)
		}
	}
	for line := range bytes.Lines(gone) {
		line = bytes.TrimSpace(line)
		if _, ok := parseHash(line); !ok {
			return sum, fmt.Errorf("%w: the list of removed blobs names %q", ErrUnsafeEntry, line)
		}
		name := string(line)
		err := root.Remove(filepath.Join("blobs", name[:2], name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return sum, fmt.Errorf("backup: update: %w", err)
		}
		sum.Removed++
	}
	return sum, nil
}
