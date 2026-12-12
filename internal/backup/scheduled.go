package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/scheduler"
)

// A dated backup is a directory named kazari-<UTC time>, laid out as Extract lays
// out an archive, so restore-backup takes it as it is. A blob's name is the hash of
// its content and never changes, so a blob the previous dated backup holds becomes
// a hard link to it: each backup is a whole restore point that costs the database
// and the blobs that are new.

// JobName is the scheduler job that writes the dated backups.
const JobName = "backup"

const (
	datedPrefix = "kazari-"
	datedLayout = "20060102-150405"
)

// DatedName is the directory name of a backup taken at at.
func DatedName(at time.Time) string { return datedPrefix + at.UTC().Format(datedLayout) }

// parseDated reports whether name is one DatedName gives, and its time.
func parseDated(name string) (time.Time, bool) {
	rest, ok := strings.CutPrefix(name, datedPrefix)
	if !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(datedLayout, rest)
	return at, err == nil && at.Format(datedLayout) == rest
}

// Dated is a complete backup in a backup directory.
type Dated struct {
	Name string
	At   time.Time
}

// ListDated returns the complete dated backups in dir, oldest first; an absent dir holds none.
func ListDated(dir string) ([]Dated, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup: list %s: %w", dir, err)
	}
	var out []Dated
	for _, e := range entries {
		if at, ok := parseDated(e.Name()); ok && e.IsDir() {
			out = append(out, Dated{Name: e.Name(), At: at})
		}
	}
	slices.SortFunc(out, func(a, b Dated) int { return a.At.Compare(b.At) })
	return out, nil
}

// DatedSummary is what WriteDated wrote.
type DatedSummary struct {
	Name   string
	Files  int   // every file, the linked ones included
	Bytes  int64 // their content
	Linked int   // blobs linked from the previous backup
	Copied int64 // content written, not linked
	// Certificates is true when the instance has some.
	Certificates bool
}

// WriteDated writes a dated backup into dir, the database, every blob, the
// certificates and config/: it stays on this host, as one over the admin socket does. It is
// built under a dot name and renamed when whole, so a directory with a dated name
// is always complete. ErrRunning and ErrNoSpace come before anything is written.
func (s *Service) WriteDated(ctx context.Context, dir string) (sum DatedSummary, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "backup.dated")
	began := time.Now()
	defer func() {
		s.observe(ctx, span, began, Summary{Files: sum.Files, Bytes: sum.Bytes, Certificates: sum.Certificates}, false, err)
	}()
	release, err := s.acquire(ctx)
	if err != nil {
		return DatedSummary{}, err
	}
	defer release()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return DatedSummary{}, fmt.Errorf("backup: %w", err)
	}
	if err := removeUnfinished(dir); err != nil {
		return DatedSummary{}, err
	}
	done, err := ListDated(dir)
	if err != nil {
		return DatedSummary{}, err
	}
	name := DatedName(s.opts.Now())
	final := filepath.Join(dir, name)
	if _, err := os.Lstat(final); err == nil {
		return DatedSummary{}, fmt.Errorf("backup: %s already exists", final)
	}

	need, err := s.databaseBytes()
	if err != nil {
		return DatedSummary{}, err
	}
	free, err := s.opts.Free(dir)
	if err != nil {
		return DatedSummary{}, fmt.Errorf("backup: free space in %s: %w", dir, err)
	}
	if free < uint64(need) {
		return DatedSummary{}, fmt.Errorf("%w: %s has %d bytes free and the database needs up to %d", ErrNoSpace, dir, free, need)
	}

	part := filepath.Join(dir, "."+name+partSuffix)
	if err := os.Mkdir(part, 0o700); err != nil {
		return DatedSummary{}, fmt.Errorf("backup: %w", err)
	}
	defer func() {
		if err != nil {
			if rerr := os.RemoveAll(part); rerr != nil {
				s.log.WarnContext(ctx, "backup: remove unfinished backup", "path", part, "err", rerr)
			}
		}
	}()

	dbPath := filepath.Join(part, filepath.Base(s.opts.DBPath))
	if err := s.db.VacuumInto(ctx, dbPath); err != nil {
		return DatedSummary{}, fmt.Errorf("backup: copy database: %w", err)
	}
	fi, err := os.Stat(dbPath)
	if err != nil {
		return DatedSummary{}, fmt.Errorf("backup: %w", err)
	}
	if err := os.Chmod(dbPath, 0o600); err != nil {
		return DatedSummary{}, fmt.Errorf("backup: %w", err)
	}
	// VACUUM INTO leaves its output unsynced.
	if err := syncFile(dbPath); err != nil {
		return DatedSummary{}, fmt.Errorf("backup: %w", err)
	}
	sum.Files, sum.Bytes, sum.Copied = 1, fi.Size(), fi.Size()

	c := &datedCopy{ctx: ctx, sum: &sum, link: s.link}
	blobs := filepath.Base(s.opts.BlobDir)
	var prev string
	if len(done) > 0 {
		prev = filepath.Join(dir, done[len(done)-1].Name, blobs)
	}
	if err := c.tree(s.opts.BlobDir, filepath.Join(part, blobs), prev, true); err != nil {
		return sum, err
	}
	if s.opts.CertDir != "" {
		before := sum.Files
		// Never linked: a renewal rewrites a certificate under the same name.
		if err := c.tree(s.opts.CertDir, filepath.Join(part, filepath.Base(s.opts.CertDir)), "", false); err != nil {
			return sum, err
		}
		sum.Certificates = sum.Files > before
	}
	if err := s.carry(part); err != nil {
		return sum, err
	}
	// Whole on the disk before it takes a dated name, which lets the oldest go.
	if err := syncDirs(part); err != nil {
		return sum, fmt.Errorf("backup: %w", err)
	}
	if err := os.Rename(part, final); err != nil {
		return sum, fmt.Errorf("backup: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return sum, fmt.Errorf("backup: %w", err)
	}
	sum.Name = name
	s.record(ctx, Summary{Files: sum.Files, Bytes: sum.Bytes, Certificates: sum.Certificates})
	return sum, nil
}

// carry writes config/ into dir as Write puts it in an archive.
func (s *Service) carry(dir string) error {
	files := map[string][]byte{}
	if s.opts.ConfigFile != nil {
		files[configEntry] = s.opts.ConfigFile
	}
	if len(s.opts.Variables)+len(s.opts.Defaults) > 0 {
		files[variablesName] = FormatVariables(s.opts.Variables, s.opts.Defaults)
	}
	for name, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		if err := syncFile(p); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
	}
	return nil
}

// removeUnfinished removes the dot directories of dated backups that a stopped run left.
func removeUnfinished(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	for _, e := range entries {
		if !isPart(e.Name()) {
			continue
		}
		if _, ok := parseDated(strings.TrimSuffix(strings.TrimPrefix(e.Name(), "."), partSuffix)); !ok {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return fmt.Errorf("backup: remove unfinished backup: %w", err)
		}
	}
	return nil
}

// PruneDated removes the oldest dated backups in dir beyond the newest keep,
// returning how many; it touches no other entry of dir.
func PruneDated(dir string, keep int) (int, error) {
	done, err := ListDated(dir)
	if err != nil || len(done) <= keep {
		return 0, err
	}
	var n int
	for _, d := range done[:len(done)-keep] {
		if err := os.RemoveAll(filepath.Join(dir, d.Name)); err != nil {
			return n, fmt.Errorf("backup: remove %s: %w", d.Name, err)
		}
		n++
	}
	return n, nil
}

type datedCopy struct {
	ctx context.Context
	sum *DatedSummary
	// link is nil once a link has failed: the filesystem has none to give.
	link func(oldname, newname string) error
}

// tree copies every regular file under src to dst, linking each one prev holds
// under the same name and size; skipDots passes over blobs still being written.
func (c *datedCopy) tree(src, dst, prev string, skipDots bool) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("backup: read %s: %w", src, err)
		}
		if !d.Type().IsRegular() || skipDots && strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if err := c.ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return fmt.Errorf("backup: read %s: %w", src, err)
		}
		out := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		if prev != "" && c.linked(filepath.Join(prev, rel), out, d) {
			return nil
		}
		n, err := copyFile(p, out)
		if errors.Is(err, fs.ErrNotExist) {
			// Only an abandoned write removes a blob while the collector is held off.
			return nil
		}
		if err != nil {
			return fmt.Errorf("backup: copy %s: %w", rel, err)
		}
		c.sum.Files++
		c.sum.Bytes += n
		c.sum.Copied += n
		return nil
	})
}

// linked links old to out when old is the same blob as d, the live one.
func (c *datedCopy) linked(old, out string, d fs.DirEntry) bool {
	if c.link == nil {
		return false
	}
	held, err := os.Lstat(old)
	if err != nil || !held.Mode().IsRegular() {
		return false
	}
	live, err := d.Info()
	if err != nil || live.Size() != held.Size() {
		return false
	}
	if err := c.link(old, out); err != nil {
		c.link = nil
		return false
	}
	c.sum.Files++
	c.sum.Linked++
	c.sum.Bytes += held.Size()
	return true
}

// Deps are what the scheduled backups need; Service is required when Config.Dir is set.
type Deps struct {
	Service *Service
	Config  Config
	Logger  *slog.Logger
}

// Register adds the job that writes a dated backup into backup.dir, when it is set.
func Register(d Deps, jobs *scheduler.Registry) {
	if d.Config.Dir == "" {
		return
	}
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	jobs.Add(scheduler.Job{
		Name:  JobName,
		About: "Writes a backup into backup.dir and removes the oldest beyond backup.keep.",
		Every: d.Config.Interval.Std(),
		Run:   func(ctx context.Context) error { return d.Service.runDated(ctx, d.Config, log) },
	})
}

func (s *Service) runDated(ctx context.Context, c Config, log *slog.Logger) error {
	done, err := ListDated(c.Dir)
	if err != nil {
		return err
	}
	// Each start schedules a run within a tenth of the interval, so a server
	// restarted often would otherwise fill keep with backups minutes apart.
	if len(done) > 0 {
		last := done[len(done)-1]
		if age := s.opts.Now().Sub(last.At); age >= 0 && age < c.Interval.Std()/2 {
			log.InfoContext(ctx, "backup: skipped, the last is less than half of backup.interval old", "last", last.Name,
				"next", "kazari admin backup takes one now")
			return nil
		}
	}
	ctx = auth.ContextWithPrincipal(ctx, auth.Principal{Handle: "scheduler"})
	sum, err := s.WriteDated(ctx, c.Dir)
	if errors.Is(err, ErrRunning) {
		log.InfoContext(ctx, "backup: skipped, another backup is running")
		return nil
	}
	if err != nil {
		return err
	}
	removed, err := PruneDated(c.Dir, c.Keep)
	log.InfoContext(ctx, "backup written", "dir", filepath.Join(c.Dir, sum.Name), "files", sum.Files, "linked", sum.Linked,
		"copied", sum.Copied, "removed", removed)
	return err
}
