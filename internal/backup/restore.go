package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

var ErrNotBackup = errors.New("backup: not a backup directory")

// restored are the entries a backup replaces; staged uploads go too, as they belong to the replaced database.
var restored = []string{"kazari.db", "kazari.db-wal", "kazari.db-shm", "blobs", "certmagic", "uploads"}

// keep are the entries that do not count against an empty target: the held lock and a stopped server's socket.
var keep = []string{"kazari.lock", "admin.sock"}

// staged is where RestoreArchive unpacks, inside the data directory so the files move
// into place by rename; one that a stopped restore left goes at the next.
const staged = ".restore.part"

type RestoreOptions struct {
	// Replace removes an instance's existing data first; without it any of it fails with ErrNotEmpty.
	Replace bool
}

type RestoreSummary struct {
	Files int
	Bytes int64
	// Carried stays in the backup: the server reads its configuration from elsewhere.
	Carried Carried
}

// Restore copies a backup directory, as Extract writes it, into dataDir (created
// when absent); the caller ensures no server runs on it. Files are readable by their
// owner alone, and as root they get the data directory's owner so the service user
// reads them. A backup without certmagic/ leaves existing certificates in place.
func Restore(src, dataDir string, opts RestoreOptions) (RestoreSummary, error) {
	// A link such as latest names the backup; the walk below would not enter it.
	if resolved, err := filepath.EvalSymlinks(src); err == nil {
		src = resolved
	}
	if fi, err := os.Stat(filepath.Join(src, "kazari.db")); err != nil || !fi.Mode().IsRegular() {
		return RestoreSummary{}, fmt.Errorf("%w: %s has no kazari.db", ErrNotBackup, src)
	}
	carried, err := restoredCarried(src)
	if err != nil {
		return RestoreSummary{}, err
	}
	if err := prepare(dataDir, opts); err != nil {
		return RestoreSummary{}, err
	}
	if err := removeReplaced(src, dataDir); err != nil {
		return RestoreSummary{}, err
	}
	owner, err := ownerOf(dataDir)
	if err != nil {
		return RestoreSummary{}, fmt.Errorf("backup: restore: %w", err)
	}
	sum := RestoreSummary{Carried: carried}
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		if rel == carriedDir {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		dst := filepath.Join(dataDir, rel)
		switch {
		case d.IsDir():
			if err := os.Mkdir(dst, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
		case d.Type().IsRegular():
			if isPart(d.Name()) {
				return nil
			}
			n, err := copyFile(path, dst)
			if err != nil {
				return err
			}
			sum.Files++
			sum.Bytes += n
		default:
			return fmt.Errorf("%w: %s is neither a file nor a directory", ErrUnsafeEntry, path)
		}
		return owner.apply(dst)
	})
	if err != nil {
		return sum, fmt.Errorf("backup: restore: %w; the data directory is incomplete, run the restore again with --force", err)
	}
	if err := syncDirs(dataDir); err != nil {
		return sum, fmt.Errorf("backup: restore: %w", err)
	}
	// The lock file the caller holds may be new, and the server opens it.
	if err := owner.apply(filepath.Join(dataDir, "kazari.lock")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return sum, fmt.Errorf("backup: restore: %w", err)
	}
	return sum, nil
}

// RestoreArchive restores an archive from Write, read from r, as Restore does a
// directory. It unpacks the whole archive inside dataDir before it removes anything,
// so an archive cut short, or one that is no backup, leaves the instance as it was;
// it needs room for the backup beside the data it replaces.
func RestoreArchive(ctx context.Context, r io.Reader, dataDir string, opts RestoreOptions) (RestoreSummary, error) {
	if err := prepare(dataDir, opts); err != nil {
		return RestoreSummary{}, err
	}
	stage := filepath.Join(dataDir, staged)
	defer os.RemoveAll(stage)
	if err := Extract(ctxReader{ctx, r}, stage); err != nil {
		return RestoreSummary{}, fmt.Errorf("%w; the data directory is as it was", err)
	}
	if fi, err := os.Stat(filepath.Join(stage, "kazari.db")); err != nil || !fi.Mode().IsRegular() {
		return RestoreSummary{}, fmt.Errorf("%w: the archive has no kazari.db", ErrNotBackup)
	}
	carried, err := restoredCarried(stage)
	if err != nil {
		return RestoreSummary{}, fmt.Errorf("%w; the data directory is as it was", err)
	}
	if err := removeReplaced(stage, dataDir); err != nil {
		return RestoreSummary{}, err
	}
	owner, err := ownerOf(dataDir)
	if err != nil {
		return RestoreSummary{}, fmt.Errorf("backup: restore: %w", err)
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return RestoreSummary{}, fmt.Errorf("backup: restore: %w", err)
	}
	sum := RestoreSummary{Carried: carried}
	for _, e := range entries {
		if e.Name() == carriedDir {
			continue
		}
		dst := filepath.Join(dataDir, e.Name())
		err := os.Rename(filepath.Join(stage, e.Name()), dst)
		if err == nil {
			err = filepath.WalkDir(dst, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Type().IsRegular() {
					info, err := d.Info()
					if err != nil {
						return err
					}
					sum.Files++
					sum.Bytes += info.Size()
				}
				return owner.apply(path)
			})
		}
		if err != nil {
			return sum, fmt.Errorf("backup: restore: %w; the data directory is incomplete, run the restore again with --force", err)
		}
	}
	if err := syncDirs(dataDir); err != nil {
		return sum, fmt.Errorf("backup: restore: %w", err)
	}
	if err := owner.apply(filepath.Join(dataDir, "kazari.lock")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return sum, fmt.Errorf("backup: restore: %w", err)
	}
	return sum, nil
}

// restoredCarried reads what dir carries for the restore's report: a list of
// names that is no list only describes the instance, so it costs the report and
// not the restore. VerifyArchive and Verify report it.
func restoredCarried(dir string) (Carried, error) {
	c, err := readCarried(dir)
	if errors.Is(err, ErrVariables) {
		c.Variables, c.Defaults = nil, nil
		return c, nil
	}
	return c, err
}

const sqliteHeader = "SQLite format 3\x00"

func IsDatabase(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	head := make([]byte, len(sqliteHeader))
	if _, err := io.ReadFull(f, head); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return string(head) == sqliteHeader, nil
}

// ErrNoInstance: a database copy holds no blobs, so it goes back only over the instance it came from.
var ErrNoInstance = errors.New("backup: the data directory holds no instance")

var ErrLiveDatabase = errors.New("backup: the database to restore is the instance's own")

// RestoreDatabase puts the database file at src in place of dataDir's and drops the
// staged uploads that belonged to the one replaced. The blobs and certificates stay: a
// copy from before a migration has none, and the blobs its pages need are still there.
func RestoreDatabase(src, dataDir string, opts RestoreOptions) (RestoreSummary, error) {
	dst := filepath.Join(dataDir, "kazari.db")
	live, err := os.Stat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return RestoreSummary{}, fmt.Errorf("%w: %s", ErrNoInstance, dataDir)
	} else if err != nil {
		return RestoreSummary{}, fmt.Errorf("backup: restore: %w", err)
	}
	if fi, err := os.Stat(src); err == nil && os.SameFile(fi, live) {
		return RestoreSummary{}, ErrLiveDatabase
	}
	if err := prepare(dataDir, opts); err != nil {
		return RestoreSummary{}, err
	}
	stage := filepath.Join(dataDir, staged)
	n, err := copyFile(src, stage)
	if err != nil {
		os.Remove(stage)
		return RestoreSummary{}, fmt.Errorf("backup: restore: %w; the data directory is as it was", err)
	}
	// The old database's journal goes before the rename: replayed into the copy, it would corrupt it.
	for _, name := range []string{"kazari.db-wal", "kazari.db-shm", "uploads"} {
		if err := os.RemoveAll(filepath.Join(dataDir, name)); err != nil {
			return RestoreSummary{}, fmt.Errorf("backup: restore: %w; run the restore again", err)
		}
	}
	if err := os.Rename(stage, dst); err != nil {
		return RestoreSummary{}, fmt.Errorf("backup: restore: %w; run the restore again", err)
	}
	if err := syncDir(dataDir); err != nil {
		return RestoreSummary{}, fmt.Errorf("backup: restore: %w", err)
	}
	owner, err := ownerOf(dataDir)
	if err == nil {
		err = owner.apply(dst)
	}
	if err == nil {
		if err = owner.apply(filepath.Join(dataDir, "kazari.lock")); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err != nil {
		return RestoreSummary{}, fmt.Errorf("backup: restore: %w", err)
	}
	return RestoreSummary{Files: 1, Bytes: n}, nil
}

// prepare makes dataDir and fails with ErrNotEmpty when it holds an instance and opts do not replace it.
func prepare(dataDir string, opts RestoreOptions) error {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return fmt.Errorf("backup: restore: %w", err)
	}
	if err := os.RemoveAll(filepath.Join(dataDir, staged)); err != nil {
		return fmt.Errorf("backup: restore: %w", err)
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return fmt.Errorf("backup: restore: %w", err)
	}
	for _, e := range entries {
		if !slices.Contains(keep, e.Name()) && !opts.Replace {
			return fmt.Errorf("%w: %s", ErrNotEmpty, dataDir)
		}
	}
	return nil
}

// removeReplaced removes from dataDir what the backup in src replaces: its certificates only when src has some.
func removeReplaced(src, dataDir string) error {
	_, certsErr := os.Stat(filepath.Join(src, "certmagic"))
	for _, name := range restored {
		if name == "certmagic" && certsErr != nil {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dataDir, name)); err != nil {
			return fmt.Errorf("backup: restore: %w", err)
		}
	}
	return nil
}

func copyFile(src, dst string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return n, err
}
