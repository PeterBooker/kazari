package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/scheduler"
)

// A dated backup is a directory named kazari-<instance>-<UTC time>, laid out as Extract lays
// out an archive, so restore-backup takes it as it is. A blob's name is the hash of
// its content and never changes, so a blob the previous dated backup holds becomes
// a hard link to it once its content is read and still matches its name: each
// backup is a whole restore point that costs the database and the blobs that are
// new, and a copy damaged on the backup disk is never linked into the next.

// futureSlack is how far past the clock a dated name may lie and still be listed:
// a later one was named while the clock ran ahead, and would otherwise outrank,
// and so remove, every backup taken since.
const futureSlack = time.Hour

const datedLayout = "20060102-150405"

// DatedName is the directory name of instance's backup taken at at. The instance
// keeps two servers that share a directory from ranking, and removing, each other's.
func DatedName(instance string, at time.Time) string {
	return namePrefix(instance) + at.UTC().Format(datedLayout)
}

// parseDated reports whether name is one DatedName gives for instance, and its time.
func parseDated(instance, name string) (time.Time, bool) {
	rest, ok := strings.CutPrefix(name, namePrefix(instance))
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

// ListDated returns instance's complete dated backups in dir, oldest first; an
// absent dir holds none. Those named more than futureSlack past now are left out,
// so nothing the server does touches them.
func ListDated(dir, instance string, now time.Time) ([]Dated, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup: list %s: %w", dir, err)
	}
	var done []Dated
	for _, e := range entries {
		if at, ok := parseDated(instance, e.Name()); ok && e.IsDir() && !at.After(now.Add(futureSlack)) {
			done = append(done, Dated{Name: e.Name(), At: at})
		}
	}
	slices.SortFunc(done, func(a, b Dated) int { return a.At.Compare(b.At) })
	return done, nil
}

// DatedSummary is what WriteDated wrote.
type DatedSummary struct {
	Name   string
	Files  int   // every file, the linked ones included
	Bytes  int64 // their content
	Linked int   // blobs linked from the previous backup
	Copied int64 // content written, not linked
	// Damaged are blobs of the previous backup whose content no longer matched
	// their name, copied afresh: the disk under the backups loses data.
	Damaged []string
	// Certificates is true when the instance has some.
	Certificates bool
}

// WriteDated writes a dated backup into dir, the database, every blob and the
// certificates: it stays on this host, as one over the admin socket does. It is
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
	if err := removeUnfinished(dir, s.opts.Instance); err != nil {
		return DatedSummary{}, err
	}
	now := s.opts.Now()
	done, err := ListDated(dir, s.opts.Instance, now)
	if err != nil {
		return DatedSummary{}, err
	}
	name := DatedName(s.opts.Instance, now)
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
	if err := checkCopy(ctx, dbPath); err != nil {
		return DatedSummary{}, err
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

// checkCopy fails when SQLite's integrity check finds the database copy at path
// damaged: otherwise only the restore that needs it would find out.
func checkCopy(ctx context.Context, path string) error {
	d, err := db.OpenReadOnly(ctx, path)
	if err != nil {
		return fmt.Errorf("backup: check the database copy: %w", err)
	}
	defer d.Close()
	problems, err := d.IntegrityCheck(ctx)
	if err != nil {
		return fmt.Errorf("backup: check the database copy: %w", err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("backup: the database copy fails SQLite's integrity check, %d problems, the first: %s", len(problems), problems[0])
	}
	return nil
}

// removeUnfinished removes the dot directories of instance's dated backups that a stopped run left.
func removeUnfinished(dir, instance string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	for _, e := range entries {
		if !isPart(e.Name()) {
			continue
		}
		if _, ok := parseDated(instance, strings.TrimSuffix(strings.TrimPrefix(e.Name(), "."), partSuffix)); !ok {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return fmt.Errorf("backup: remove unfinished backup: %w", err)
		}
	}
	return nil
}

// PruneDated keeps written, the backup just taken, and the newest keep-1 others
// that ListDated lists, and removes the older ones, returning how many. It touches
// no other entry of dir.
func PruneDated(dir, instance string, keep int, now time.Time, written string) (removed int, err error) {
	done, err := ListDated(dir, instance, now)
	if err != nil {
		return 0, err
	}
	done = slices.DeleteFunc(done, func(d Dated) bool { return d.Name == written })
	keep = max(keep, 1)
	if len(done) <= keep-1 {
		return 0, nil
	}
	for _, d := range done[:len(done)-(keep-1)] {
		if err := os.RemoveAll(filepath.Join(dir, d.Name)); err != nil {
			return removed, fmt.Errorf("backup: remove %s: %w", d.Name, err)
		}
		removed++
	}
	return removed, nil
}

// ScheduledReport is what a run of the backup job did.
type ScheduledReport struct {
	// Skipped says why no backup was written; "" when one was.
	Skipped string
	Written DatedSummary
	Removed int
}

// Scheduled is a run of the job that keeps c.Keep dated backups in c.Dir: it writes
// one as the scheduler, then removes the oldest. On its schedule a run skips while
// the newest backup is less than half an interval old, or another backup runs, so
// a server restarted often does not fill keep with backups minutes apart; a
// triggered run never skips.
func (s *Service) Scheduled(ctx context.Context, c Config, triggered bool) (ScheduledReport, error) {
	now := s.opts.Now()
	done, err := ListDated(c.Dir, s.opts.Instance, now)
	if err != nil {
		return ScheduledReport{}, err
	}
	var rep ScheduledReport
	if !triggered && len(done) > 0 {
		last := done[len(done)-1]
		if age := now.Sub(last.At); age >= 0 && age < c.Interval.Std()/2 {
			rep.Skipped = "the last, " + last.Name + ", is less than half of backup.interval old"
			return rep, nil
		}
	}
	ctx = auth.ContextWithPrincipal(ctx, auth.Principal{Handle: "scheduler"})
	rep.Written, err = s.WriteDated(ctx, c.Dir)
	if errors.Is(err, ErrRunning) && !triggered {
		rep.Skipped = "another backup is running"
		return rep, nil
	}
	if err != nil {
		return rep, err
	}
	rep.Removed, err = PruneDated(c.Dir, s.opts.Instance, c.Keep, now, rep.Written.Name)
	return rep, err
}

// Job is the backup job, which runs Scheduled every c.Interval and logs what it did.
func (s *Service) Job(c Config) scheduler.Job {
	return scheduler.Job{Name: "backup", About: "Writes a backup into backup.dir and removes the oldest beyond backup.keep.", Every: c.Interval.Std(), Run: func(ctx context.Context) error {
		rep, err := s.Scheduled(ctx, c, scheduler.Triggered(ctx))
		if rep.Skipped != "" {
			s.log.InfoContext(ctx, "backup: skipped, "+rep.Skipped, "next", "kazari admin jobs run backup takes one now")
			return err
		}
		if w := rep.Written; len(w.Damaged) > 0 {
			s.log.WarnContext(ctx, "backup: blobs of the previous backup were damaged on its disk, copied afresh; check the disk under backup.dir",
				"dir", c.Dir, "blobs", w.Damaged)
		}
		if w := rep.Written; w.Name != "" {
			s.log.InfoContext(ctx, "backup written", "dir", filepath.Join(c.Dir, w.Name), "files", w.Files,
				"linked", w.Linked, "copied", w.Copied, "removed", rep.Removed)
		}
		return err
	}}
}

type datedCopy struct {
	ctx context.Context
	sum *DatedSummary
	// link is nil once a link has failed: the filesystem has none to give.
	link func(oldname, newname string) error
}

// tree copies every regular file under src to dst, linking each blob prev holds
// intact; skipDots passes over blobs still being written.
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

// linked links old to out when old is the blob d, the live one, intact.
func (c *datedCopy) linked(old, out string, d fs.DirEntry) bool {
	sum, ok := parseHash([]byte(d.Name()))
	if c.link == nil || !ok {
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
	// Every later backup would share a copy damaged since it was written.
	if intact, err := c.intact(old, sum); err != nil || !intact {
		if err == nil {
			c.sum.Damaged = append(c.sum.Damaged, d.Name())
		}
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

func (c *datedCopy) intact(path string, sum hash) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, intact, err := hashes(ctxReader{c.ctx, f}, sum)
	return intact, err
}
