package backup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/PeterBooker/kazari/internal/db"
)

// ErrLive is a data directory a server has open: its database is still changing.
var ErrLive = errors.New("backup: the directory is the data directory of a running server")

type VerifyOptions struct {
	// Referenced lists the blobs the database refers to, as artifact.ReferencedBlobs does.
	Referenced func(ctx context.Context, d *db.DB) ([]string, error)
	// TempDir holds the database of an archive while it is checked.
	TempDir string
}

// Verification is what a check of a backup found. A blob is named by the hash of
// its content, so a blob is intact when its content still hashes to its name.
type Verification struct {
	// Integrity is what SQLite's integrity check found wrong with the database.
	Integrity []string `json:"integrity,omitempty"`
	// BlobsChecked is false when the database is too damaged to list its blobs.
	BlobsChecked bool     `json:"blobs_checked"`
	Blobs        int      `json:"blobs"` // the database refers to
	Bytes        int64    `json:"bytes"` // of the blobs read whole
	Missing      []string `json:"missing,omitempty"`
	Damaged      []string `json:"damaged,omitempty"`
	Carried
}

func (v Verification) OK() bool {
	return len(v.Integrity) == 0 && v.BlobsChecked && len(v.Missing) == 0 && len(v.Damaged) == 0
}

// Verify checks a backup directory, as Extract or Update writes it, reading it and
// changing nothing: the database passes SQLite's integrity check, and every blob it
// refers to is there with the content its name promises.
func Verify(ctx context.Context, dir string, opts VerifyOptions) (Verification, error) {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	path := filepath.Join(dir, "kazari.db")
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return Verification{}, fmt.Errorf("%w: %s has no kazari.db", ErrNotBackup, dir)
	}
	if _, err := os.Lstat(path + "-wal"); err == nil {
		return Verification{}, fmt.Errorf("%w: %s", ErrLive, dir)
	}
	if err := plainTree(dir); err != nil {
		return Verification{}, err
	}
	carried, err := readCarried(dir)
	if err != nil {
		return Verification{}, err
	}
	v := Verification{Carried: carried}
	refs, err := opts.database(ctx, path, &v)
	if err != nil || refs == nil {
		return v, err
	}
	for _, name := range refs {
		size, err := checkBlob(ctx, dir, name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			v.Missing = append(v.Missing, name)
		case errors.Is(err, errDamaged):
			v.Damaged = append(v.Damaged, name)
		case err != nil:
			return v, fmt.Errorf("backup: verify: %w", err)
		default:
			v.Bytes += size
		}
	}
	return v, nil
}

// VerifyArchive checks an archive from Write as Verify does a directory, reading it
// once from r; only the database is written to disk, in opts.TempDir.
func VerifyArchive(ctx context.Context, r io.Reader, opts VerifyOptions) (Verification, error) {
	tmp, err := os.MkdirTemp(opts.TempDir, "kazari-verify-")
	if err != nil {
		return Verification{}, fmt.Errorf("backup: verify: %w", err)
	}
	defer os.RemoveAll(tmp)
	// Directory entries are made in here, empty: unpack makes every one it reads.
	dirs := filepath.Join(tmp, "dirs")
	if err := os.Mkdir(dirs, 0o700); err != nil {
		return Verification{}, fmt.Errorf("backup: verify: %w", err)
	}
	root, err := os.OpenRoot(dirs)
	if err != nil {
		return Verification{}, fmt.Errorf("backup: verify: %w", err)
	}
	defer root.Close()

	var (
		v        Verification
		database = filepath.Join(tmp, "kazari.db")
		haveDB   bool
		sizes    = map[hash]int64{}
		damaged  = map[hash]bool{}
	)
	err = unpack(ctxReader{ctx, r}, root, func(name string, body io.Reader) error {
		switch slash := filepath.ToSlash(name); {
		case slash == "kazari.db":
			f, err := os.OpenFile(database, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, body)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			haveDB = err == nil
			return err
		case slash == configEntry:
			v.Config = true
		case slash == variablesName:
			data, err := io.ReadAll(io.LimitReader(body, maxVariables+1))
			if err == nil {
				v.Variables, v.Defaults, err = ParseVariables(data)
			}
			return err
		default:
			if sum, ok := blobName(slash); ok {
				size, intact, err := hashes(body, sum)
				if err != nil {
					return err
				}
				if intact {
					sizes[sum] = size
				} else {
					damaged[sum] = true
				}
			}
		}
		_, err := io.Copy(io.Discard, body)
		return err
	})
	if err != nil {
		return v, fmt.Errorf("backup: verify: %w", err)
	}
	if !haveDB {
		return v, fmt.Errorf("%w: the archive has no kazari.db", ErrNotBackup)
	}
	refs, err := opts.database(ctx, database, &v)
	if err != nil || refs == nil {
		return v, err
	}
	for _, name := range refs {
		sum, _ := parseHash([]byte(name))
		size, ok := sizes[sum]
		switch {
		case damaged[sum]:
			v.Damaged = append(v.Damaged, name)
		case !ok:
			v.Missing = append(v.Missing, name)
		default:
			v.Bytes += size
		}
	}
	return v, nil
}

// database runs the integrity check into v and returns the blobs the database
// refers to, nil when it is too damaged to list them; a reference that is no hash
// is counted missing, as no file can have its name.
func (o VerifyOptions) database(ctx context.Context, path string, v *Verification) ([]string, error) {
	if ok, err := IsDatabase(path); err != nil {
		return nil, fmt.Errorf("backup: verify: %w", err)
	} else if !ok {
		return nil, fmt.Errorf("%w: kazari.db is not a SQLite database", ErrNotBackup)
	}
	d, err := db.OpenReadOnly(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("backup: verify: %w", err)
	}
	defer d.Close()
	if v.Integrity, err = d.IntegrityCheck(ctx); err != nil {
		return nil, fmt.Errorf("backup: verify: %w", err)
	}
	refs, err := o.Referenced(ctx, d)
	if err != nil {
		if len(v.Integrity) > 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("backup: verify: %w", err)
	}
	v.BlobsChecked = true
	v.Blobs = len(refs)
	valid := refs[:0:0]
	for _, name := range refs {
		if _, ok := parseHash([]byte(name)); ok {
			valid = append(valid, name)
		} else {
			v.Missing = append(v.Missing, name)
		}
	}
	return valid, nil
}

// plainTree fails, as Restore does, on an entry of dir that is neither a file nor a directory.
func plainTree(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("backup: verify: %w", err)
		}
		if d.IsDir() || d.Type().IsRegular() {
			return nil
		}
		return fmt.Errorf("%w: %s is neither a file nor a directory", ErrUnsafeEntry, path)
	})
}

var errDamaged = errors.New("backup: the blob's content does not match its name")

// checkBlob reads the blob named name in dir's blobs/, which the blob store lays out as <hash[0:2]>/<hash>.
func checkBlob(ctx context.Context, dir, name string) (int64, error) {
	sum, _ := parseHash([]byte(name))
	f, err := os.Open(filepath.Join(dir, "blobs", name[:2], name))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	size, intact, err := hashes(ctxReader{ctx, f}, sum)
	if err == nil && !intact {
		err = errDamaged
	}
	return size, err
}

// blobName returns the hash of an archive entry in blobs/, where the store would find it.
func blobName(name string) (hash, bool) {
	dir, base := filepath.ToSlash(filepath.Dir(name)), filepath.Base(name)
	sum, ok := parseHash([]byte(base))
	return sum, ok && dir == "blobs/"+base[:2]
}

func hashes(r io.Reader, want hash) (int64, bool, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return n, false, err
	}
	return n, hash(h.Sum(nil)) == want, nil
}
