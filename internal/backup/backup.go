// Package backup writes an instance's data as one tar stream laid out as the data
// directory is: a consistent database copy first, then every blob, so each blob the
// copy refers to is in the archive. Extract unpacks it for a stopped server.
// WriteDated writes the same layout straight into a dated directory, for the
// backups the server schedules itself.
package backup

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/disk"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/instrument"
)

const scope = "github.com/PeterBooker/kazari/internal/backup"

const (
	filesKey = attribute.Key("kazari.backup.file_count")
	sizeKey  = attribute.Key("kazari.backup.size")
	certsKey = attribute.Key("kazari.backup.certificates")
)

var (
	ErrRunning = errcode.Shown(errcode.BackupRunning, "backup: a backup is already running", "a backup is already running; wait for it to finish")
	ErrNoSpace = errcode.Text(errcode.NoSpace, "backup: not enough free space for the database copy")
)

type Database interface {
	// path must not exist.
	VacuumInto(ctx context.Context, path string) error
}

// Options configures a Service. The paths lie directly in the data directory;
// their base names are the names in the archive.
type Options struct {
	DBPath  string // the database file, e.g. <data>/kazari.db
	BlobDir string // e.g. <data>/blobs
	CertDir string // e.g. <data>/certmagic; "" when there is none
	TempDir string
	Free    func(path string) (uint64, error)
	Now     func() time.Time
	Logger  *slog.Logger // nil means slog.Default()
	// Audit records each archive written: it holds every page and credential hash. Nil records nothing.
	Audit     audit.Recorder
	Telemetry instrument.Providers
	// ConfigFile, Variables and Defaults go into each archive under config/, for a
	// restore on another host: the configuration file the server started with, nil
	// when there is none, and the names of the variables it reads, those with a
	// default in the file apart.
	ConfigFile []byte
	Variables  []string
	Defaults   []string
}

type WriteOptions struct {
	// Certs adds the private keys; leave it off for an archive that leaves the host.
	Certs bool
	// Held are the blobs the caller has: the archive leaves them out and ends
	// with the entry that lists those the instance has dropped, for Update. Nil
	// writes every blob.
	Held *Held
}

type Summary struct {
	Files int   // entries written
	Bytes int64 // their content, without the tar framing
	// Certificates is true only when asked for and present.
	Certificates bool
	Skipped      int // blobs left out because the caller holds them
}

type Estimate struct {
	DatabaseBytes int64  // the database file and its write-ahead log
	BlobBytes     int64  // every file under the blob directory
	FreeBytes     uint64 // free in the temporary directory
}

// Size approximates the archive's content, give or take tar framing and compaction.
func (e Estimate) Size() int64 { return e.DatabaseBytes + e.BlobBytes }

// Service writes backups one at a time and keeps the garbage collector from
// deleting blobs meanwhile.
//
// Write holds one slot for its whole run, waiting out a collection; the collector
// takes it with HoldGC and skips its run when a backup has it, since a blob deleted
// between the database copy and its archive entry would leave the copy dangling.
type Service struct {
	db   Database
	opts Options
	log  *slog.Logger

	running atomic.Bool
	slot    chan struct{}
	// link is os.Link but in tests of a filesystem without hard links.
	link func(oldname, newname string) error

	tracer   trace.Tracer
	duration metric.Float64Histogram
	size     metric.Int64Histogram
	// lastSuccess is unix nanoseconds; 0 until a backup finishes.
	lastSuccess atomic.Int64
}

func New(db Database, opts Options) *Service {
	if opts.Free == nil {
		opts.Free = func(path string) (uint64, error) {
			free, _, err := disk.Usage(path)
			return free, err
		}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	s := &Service{db: db, opts: opts, log: log, slot: make(chan struct{}, 1), link: os.Link, tracer: opts.Telemetry.Tracer(scope)}
	s.instruments(opts.Telemetry.Meter(scope))
	return s
}

func (s *Service) instruments(m metric.Meter) {
	s.duration = instrument.Handle(m.Float64Histogram("kazari.backup.duration",
		metric.WithUnit("s"), metric.WithDescription("Duration of backups, refused and failed ones included."),
		metric.WithExplicitBucketBoundaries(0.04, 0.16, 0.64, 2.56, 10.24, 40.96, 163.84, 655.36)))
	s.size = instrument.Handle(m.Int64Histogram("kazari.backup.size",
		metric.WithUnit("By"), metric.WithDescription("Content of each backup archive written."),
		metric.WithExplicitBucketBoundaries(1<<20, 4<<20, 16<<20, 64<<20, 256<<20, 1<<30, 4<<30, 16<<30, 64<<30)))
	// An alert on its age detects a stopped backup timer; a server that has written none reports nothing.
	last := instrument.Handle(m.Float64ObservableGauge("kazari.backup.last_success.timestamp",
		metric.WithUnit("s"), metric.WithDescription("When the last backup was written, in seconds since the Unix epoch.")))
	_ = instrument.Handle(m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		if at := s.lastSuccess.Load(); at != 0 {
			o.ObserveFloat64(last, float64(at)/1e9)
		}
		return nil
	}, last))
}

// Load takes the time of the last backup from the audit log, so a restart
// does not forget it: an alert on its age would otherwise go quiet.
func (s *Service) Load(ctx context.Context, r audit.Reader) error {
	p, err := r.List(ctx, audit.Query{Actions: []string{audit.BackupCreate}, Limit: 1})
	if err != nil {
		return fmt.Errorf("backup: last backup: %w", err)
	}
	if len(p.Events) > 0 {
		s.lastSuccess.CompareAndSwap(0, p.Events[0].At.UnixNano())
	}
	return nil
}

func (s *Service) LastSuccess() time.Time {
	at := s.lastSuccess.Load()
	if at == 0 {
		return time.Time{}
	}
	return time.Unix(0, at)
}

// codeCanceled is a backup that ended because its reader did.
const codeCanceled = "canceled"

// errorCode names outcomes that are the caller's doing; gone reports a failed write to the caller.
func errorCode(err error, gone bool) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrRunning), errors.Is(err, ErrNoSpace):
		return errcode.CodeOf(err)
	case gone, errors.Is(err, context.Canceled):
		return codeCanceled
	}
	return instrument.CodeInternal
}

// sink notes whether a write to the caller failed, to tell a reader that left from a server fault.
type sink struct {
	w      io.Writer
	failed bool
}

func (s *sink) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil {
		s.failed = true
	}
	return n, err
}

func (s *Service) observe(ctx context.Context, span trace.Span, began time.Time, sum Summary, gone bool, err error) {
	code := errorCode(err, gone)
	if span.IsRecording() {
		span.SetAttributes(filesKey.Int(sum.Files), sizeKey.Int64(sum.Bytes), certsKey.Bool(sum.Certificates))
	}
	instrument.End(span, err, code)
	var attrs []attribute.KeyValue
	if code != "" {
		attrs = append(attrs, semconv.ErrorTypeKey.String(code))
	}
	s.duration.Record(ctx, time.Since(began).Seconds(), metric.WithAttributes(attrs...))
	if err == nil {
		s.size.Record(ctx, sum.Bytes)
		s.lastSuccess.Store(s.opts.Now().UnixNano())
	}
}

// HoldGC is for the garbage collector: ok is false while a backup runs, otherwise
// a backup that starts waits for release.
func (s *Service) HoldGC() (release func(), ok bool) {
	select {
	case s.slot <- struct{}{}:
		return func() { <-s.slot }, true
	default:
		return nil, false
	}
}

func (s *Service) Estimate(ctx context.Context) (Estimate, error) {
	var e Estimate
	var err error
	if e.DatabaseBytes, err = s.databaseBytes(); err != nil {
		return Estimate{}, err
	}
	if err := ctx.Err(); err != nil {
		return Estimate{}, err
	}
	if e.BlobBytes, err = disk.TreeSize(s.opts.BlobDir); err != nil {
		return Estimate{}, fmt.Errorf("backup: measure blobs: %w", err)
	}
	if e.FreeBytes, err = s.opts.Free(s.opts.TempDir); err != nil {
		return Estimate{}, fmt.Errorf("backup: free space in %s: %w", s.opts.TempDir, err)
	}
	return e, nil
}

// databaseBytes is an upper bound: the file plus the write-ahead log, whose pages the copy folds in.
func (s *Service) databaseBytes() (int64, error) {
	var total int64
	for _, p := range []string{s.opts.DBPath, s.opts.DBPath + "-wal"} {
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("backup: measure database: %w", err)
		}
		total += fi.Size()
	}
	return total, nil
}

// Write streams a backup to w, uncompressed since most large blobs already are.
// ErrRunning or ErrNoSpace come before anything is written; after a later error w
// holds a truncated archive.
func (s *Service) Write(ctx context.Context, w io.Writer, o WriteOptions) (sum Summary, err error) {
	ctx, span := instrument.StartChild(ctx, s.tracer, "backup.write")
	began := time.Now()
	out := &sink{w: w}
	defer func() { s.observe(ctx, span, began, sum, out.failed, err) }()
	release, err := s.acquire(ctx)
	if err != nil {
		return Summary{}, err
	}
	defer release()

	need, err := s.databaseBytes()
	if err != nil {
		return Summary{}, err
	}
	free, err := s.opts.Free(s.opts.TempDir)
	if err != nil {
		return Summary{}, fmt.Errorf("backup: free space in %s: %w", s.opts.TempDir, err)
	}
	if free < uint64(need) {
		return Summary{}, fmt.Errorf("%w: %s has %d bytes free and the copy needs up to %d", ErrNoSpace, s.opts.TempDir, free, need)
	}

	copyPath, err := tempName(s.opts.TempDir)
	if err != nil {
		return Summary{}, err
	}
	defer func() {
		if rerr := os.Remove(copyPath); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			s.log.WarnContext(ctx, "backup: remove database copy", "path", copyPath, "err", rerr)
		}
	}()
	if err := s.db.VacuumInto(ctx, copyPath); err != nil {
		return Summary{}, fmt.Errorf("backup: copy database: %w", err)
	}

	a := &archive{ctx: ctx, tw: tar.NewWriter(out)}
	if err := a.file(copyPath, filepath.Base(s.opts.DBPath), s.opts.Now()); err != nil {
		return a.sum, err
	}
	// Dot files in the blob directory are blobs still being written.
	err = a.tree(s.opts.BlobDir, func(name string) bool {
		if o.Held.holds(name) {
			a.sum.Skipped++
			return true
		}
		return strings.HasPrefix(name, ".")
	})
	if err != nil {
		return a.sum, err
	}
	if o.Certs && s.opts.CertDir != "" {
		before := a.sum.Files
		if err := a.tree(s.opts.CertDir, nil); err != nil {
			return a.sum, err
		}
		a.sum.Certificates = a.sum.Files > before
	}
	if s.opts.ConfigFile != nil {
		if err := a.bytes(configEntry, s.opts.ConfigFile, s.opts.Now()); err != nil {
			return a.sum, err
		}
	}
	if len(s.opts.Variables)+len(s.opts.Defaults) > 0 {
		if err := a.bytes(variablesName, FormatVariables(s.opts.Variables, s.opts.Defaults), s.opts.Now()); err != nil {
			return a.sum, err
		}
	}
	// Last, when every blob the instance has was seen.
	if gone := o.Held.gone(); len(gone) > 0 {
		if err := a.bytes(goneName, gone, s.opts.Now()); err != nil {
			return a.sum, err
		}
	}
	if err := a.tw.Close(); err != nil {
		return a.sum, fmt.Errorf("backup: finish archive: %w", err)
	}
	s.record(ctx, a.sum)
	return a.sum, nil
}

// acquire makes the caller the one backup running, once the garbage collector has let go.
func (s *Service) acquire(ctx context.Context) (release func(), err error) {
	if !s.running.CompareAndSwap(false, true) {
		return nil, ErrRunning
	}
	select {
	case s.slot <- struct{}{}:
		return func() { <-s.slot; s.running.Store(false) }, nil
	case <-ctx.Done():
		s.running.Store(false)
		return nil, fmt.Errorf("backup: waiting for the garbage collector: %w", ctx.Err())
	}
}

func (s *Service) record(ctx context.Context, sum Summary) {
	if s.opts.Audit == nil {
		return
	}
	actor := "admin"
	if p, ok := auth.FromContext(ctx); ok && p.Handle != "" {
		actor = p.Handle
	}
	err := s.opts.Audit.Record(ctx, audit.Event{At: s.opts.Now(), Actor: actor, Action: audit.BackupCreate, Details: map[string]string{
		"files": strconv.Itoa(sum.Files), "bytes": strconv.FormatInt(sum.Bytes, 10), "certificates": strconv.FormatBool(sum.Certificates),
	}})
	if err != nil {
		s.log.WarnContext(ctx, "backup: audit", "err", err)
	}
}

// FileName is kazari-<instance>-<UTC time>.tar, the name reduced to what is safe unquoted in a header.
func FileName(instance string, at time.Time) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return -1
	}, strings.ToLower(instance))
	if name != "" {
		name += "-"
	}
	return "kazari-" + name + at.UTC().Format("20060102-150405") + ".tar"
}

const tempPrefix = "backup-"

func tempName(dir string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("backup: name database copy: %w", err)
	}
	return filepath.Join(dir, tempPrefix+hex.EncodeToString(b[:])+".db"), nil
}

// RemoveStale removes database copies older than before that a crash left, returning how many.
func RemoveStale(dir string, before time.Time) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("backup: remove stale copies: %w", err)
	}
	var (
		n    int
		errs []error
	)
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasPrefix(e.Name(), tempPrefix) {
			continue
		}
		info, err := e.Info()
		if err == nil && !info.ModTime().Before(before) {
			continue
		}
		if err == nil {
			err = os.Remove(filepath.Join(dir, e.Name()))
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("backup: remove stale copy: %w", err))
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

type archive struct {
	ctx context.Context
	tw  *tar.Writer
	sum Summary
}

// tree adds every regular file under root in lexical order, named from root's base
// name, but those whose name skip reports.
func (a *archive) tree(root string, skip func(name string) bool) error {
	base := filepath.Base(root)
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("backup: read %s: %w", base, err)
		}
		if !d.Type().IsRegular() || skip != nil && skip(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return fmt.Errorf("backup: read %s: %w", base, err)
		}
		return a.file(p, path.Join(base, filepath.ToSlash(rel)), time.Time{})
	})
}

// file adds p as name; a zero mtime keeps the file's own. A vanished file was never
// referenced: only an abandoned write removes one while the collector is held off.
func (a *archive) file(p, name string, mtime time.Time) error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if mtime.IsZero() {
		mtime = fi.ModTime()
	}
	hdr := &tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Size:     fi.Size(),
		Mode:     0o600,
		// Whole seconds: a finer time costs an extended header, 1 KiB, for
		// every blob.
		ModTime: mtime.UTC().Truncate(time.Second),
	}
	if err := a.tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("backup: write %s: %w", name, err)
	}
	// Exactly the size the header promised, whatever happens to the file.
	n, err := io.CopyN(a.tw, ctxReader{a.ctx, f}, fi.Size())
	a.sum.Bytes += n
	if err != nil {
		return fmt.Errorf("backup: write %s: %w", name, err)
	}
	a.sum.Files++
	return nil
}

// bytes adds an entry that is no file of the data directory.
func (a *archive) bytes(name string, content []byte, mtime time.Time) error {
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(content)), Mode: 0o600, ModTime: mtime.UTC().Truncate(time.Second)}
	if err := a.tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("backup: write %s: %w", name, err)
	}
	if _, err := a.tw.Write(content); err != nil {
		return fmt.Errorf("backup: write %s: %w", name, err)
	}
	return nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
