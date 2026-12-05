package artifact

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/lru"
)

const (
	// WriteShared lets any authenticated actor change any artifact.
	WriteShared = "shared"
	// WriteOwner limits changes to the owner and admins.
	WriteOwner = "owner"
)

const (
	DefaultMaxVersionBytes = 50 << 20
	DefaultMaxFileBytes    = 25 << 20
	DefaultGrace           = 14 * 24 * time.Hour
	DefaultRetention       = 30 * 24 * time.Hour
	DefaultTombstone       = 90 * 24 * time.Hour
	DefaultBlobGrace       = time.Hour
	// DefaultOrphanAge is far longer than any publish, which holds blobMu
	// from its first Put to its commit. The sweep's re-check under the lock
	// already keeps a publish's files; the age is the margin for a writer
	// outside the lock, and costs only a day of a crashed publish's disk.
	DefaultOrphanAge       = 24 * time.Hour
	DefaultShareLinkTTL    = 7 * 24 * time.Hour
	DefaultMaxShareLinkTTL = 90 * 24 * time.Hour
)

const gcBatch = 1000

// OrphanSweepInterval is the least time between two orphan sweeps: each one
// reads every directory of the blob store, which costs far more than a
// garbage collection that finds nothing.
const OrphanSweepInterval = 24 * time.Hour

// Passwords hashes passwords and checks them against a hash, as the
// built-in accounts' are. user.Service implements it.
type Passwords interface {
	HashPassword(ctx context.Context, password string) (string, error)
	VerifyPassword(ctx context.Context, hash, password string) (bool, error)
}

// QuotaSource answers a user's storage quota, 0 meaning unlimited.
// user.Service implements it, NoQuotas for an instance without quotas.
type QuotaSource interface {
	QuotaBytes(ctx context.Context, handle string) (int64, error)
}

// BlobStore is the blob store a Service keeps content in, and lists for
// the orphan sweep. blob.FS implements it, checked by blobtest.RunList.
type BlobStore interface {
	blob.Store
	// List yields every stored blob, and nothing a Put has not finished. An
	// error ends the sequence.
	List(ctx context.Context) iter.Seq2[blob.Info, error]
}

// NoQuotas is the QuotaSource of an instance without quotas: every owner's
// is unlimited.
type NoQuotas struct{}

func (NoQuotas) QuotaBytes(context.Context, string) (int64, error) { return 0, nil }

// Options configures a Service. Zero values get the Default* values.
type Options struct {
	Limits
	MaxMetadataPairs int
	ReservedSlugs    []string
	DefaultGrace     time.Duration // MarkStale grace when the caller gives none
	Retention        time.Duration // soft-deleted -> purged
	Tombstone        time.Duration // purged -> slug freed
	BlobGrace        time.Duration // how long an unreferenced blob survives GC
	OrphanAge        time.Duration // how old a stored file no row records must be to be swept
	WritePolicy      string        // WriteShared (default) or WriteOwner
	// KeepVersions is how many of an artifact's newest versions survive a
	// new version, for an artifact whose MetaKeepVersions sets none; 0, its
	// zero value, keeps every version.
	KeepVersions int
	// DefaultVisibility defaults to Public.
	DefaultVisibility Visibility
	// MaxShareLinkTTL caps a share link's lifetime; links created without one
	// live DefaultShareLinkTTL, or this when shorter.
	MaxShareLinkTTL time.Duration
	// CSP is the instance's Content-Security-Policy, which the checks after a
	// publish hold pages against; AllowCSPOverride adds an artifact's
	// kazari.csp to it, as the serving path does.
	CSP              string
	AllowCSPOverride bool
	// AllowEmbedding takes an artifact's kazari.frame_ancestors; without
	// it, setting the key is refused.
	AllowEmbedding bool
	// CheckCacheEntries and CheckCacheBytes bound the cache of what those
	// checks parse out of pages and stylesheets.
	CheckCacheEntries int
	CheckCacheBytes   int64
	// Pages takes the snapshots Import publishes; nil disables Import.
	Pages PageSource
	// Passwords hashes and checks share-link passwords; nil refuses a link
	// with one.
	Passwords Passwords
	// Review says the instance keeps comments; without it review cannot be
	// turned on for an artifact, and a share link cannot carry the right to
	// comment.
	Review bool
	// OnVersion, when set, is told of every version added to an artifact
	// that had one, staged or published, once it is stored: the comments
	// on the artifact are looked for in it.
	OnVersion func(ctx context.Context, slug string, version int)
	Now       func() time.Time
	Logger    *slog.Logger // audit failures; default slog.Default()
	Telemetry instrument.Providers
}

func (o Options) withDefaults() Options {
	o.Limits = o.Limits.WithDefaults()
	if o.MaxMetadataPairs <= 0 {
		o.MaxMetadataPairs = DefaultMaxPairs
	}
	if o.DefaultGrace <= 0 {
		o.DefaultGrace = DefaultGrace
	}
	if o.Retention <= 0 {
		o.Retention = DefaultRetention
	}
	if o.Tombstone <= 0 {
		o.Tombstone = DefaultTombstone
	}
	if o.BlobGrace <= 0 {
		o.BlobGrace = DefaultBlobGrace
	}
	if o.OrphanAge <= 0 {
		o.OrphanAge = DefaultOrphanAge
	}
	if o.WritePolicy == "" {
		o.WritePolicy = WriteShared
	}
	if o.DefaultVisibility == "" {
		o.DefaultVisibility = Public
	}
	if o.MaxShareLinkTTL <= 0 {
		o.MaxShareLinkTTL = DefaultMaxShareLinkTTL
	}
	if o.CheckCacheEntries <= 0 {
		o.CheckCacheEntries = DefaultCheckCacheEntries
	}
	if o.CheckCacheBytes <= 0 {
		o.CheckCacheBytes = DefaultCheckCacheBytes
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return o
}

// Service implements the artifact operations. It is safe for concurrent
// use; the store resolves races.
type Service struct {
	store  Store
	index  BlobIndex
	blobs  BlobStore
	quotas QuotaSource
	rec    audit.Recorder
	opts   Options

	tracer trace.Tracer
	m      metrics
	refs   *lru.Cache[refKey, []reference]
	// rules holds each _redirects file as the checks read it, by its hash.
	rules *lru.Cache[string, ruleCheck]
	// headerWarnings holds what each _headers file was warned about, by its hash.
	headerWarnings *lru.Cache[string, []string]

	// blobMu orders publishes against the garbage collector: a Put of stored
	// content writes nothing, so the blob looks unreferenced until its
	// version commits. Publishes hold the read side over that window,
	// CollectGarbage, SweepOrphans and a failed publish's cleanup the write
	// side.
	blobMu sync.RWMutex

	orphanMu     sync.Mutex
	orphansSwept time.Time
}

// New returns a Service whose blobs, kept in blobs, index records; a nil
// rec discards audit events. quotas gives the owner's quota when another
// member adds a version under WriteShared, so every version is charged to
// the owner.
func New(store Store, index BlobIndex, blobs BlobStore, quotas QuotaSource, rec audit.Recorder, opts Options) *Service {
	if quotas == nil {
		// A missing source would leave versions by other members uncharged.
		panic("artifact: New needs a QuotaSource; NoQuotas for none")
	}
	if rec == nil {
		rec = audit.Nop{}
	}
	meter := opts.Telemetry.Meter(scope)
	opts = opts.withDefaults()
	s := &Service{store: store, index: index, blobs: blobs, quotas: quotas, rec: rec, opts: opts,
		tracer: opts.Telemetry.Tracer(scope), m: newMetrics(meter), refs: lru.New[refKey, []reference](opts.CheckCacheEntries, opts.CheckCacheBytes),
		rules:          lru.New[string, ruleCheck](ruleCacheEntries, ruleCacheBytes),
		headerWarnings: lru.New[string, []string](headerCacheEntries, headerCacheBytes)}
	s.observeCensus(meter)
	return s
}

func (s *Service) now() time.Time { return s.opts.Now().UTC() }

func (s *Service) canWrite(actor Actor, a *Artifact) bool {
	if s.opts.WritePolicy == WriteShared {
		return true
	}
	return actor.Admin || actor.Handle == a.OwnerHandle
}

// canRead reports whether actor may see the artifact: anyone a live one,
// and an offline one (unpublished or soft-deleted) only admins, the owner
// and those involved in it, as the listing shows it.
func canRead(actor Actor, a *Artifact, involved bool) bool {
	if a.UnpublishedAt == nil && a.DeletedAt == nil {
		return true
	}
	return actor.Admin || (actor.Handle != "" && actor.Handle == a.OwnerHandle) || involved
}

// involved reports whether actor created or updated the artifact, for
// canRead; false when the answer cannot matter. It is asked before the
// store's transaction: the actor rows only ever grow, so an earlier answer
// never allows what a current one would refuse.
func (s *Service) involved(ctx context.Context, actor Actor, slug string) (bool, error) {
	if actor.Admin || actor.Handle == "" {
		return false, nil
	}
	return s.store.Involved(ctx, slug, actor.Handle)
}

// record logs a failure rather than returning it: the change it describes
// has already happened.
func (s *Service) record(ctx context.Context, actor Actor, action, slug string, details map[string]string) {
	if actor.Credential != "" {
		details = maps.Clone(details)
		if details == nil {
			details = map[string]string{}
		}
		details["credential"] = actor.Credential
	}
	s.m.actions.Add(ctx, 1, metric.WithAttributes(auditActionKey.String(action), surfaceAttr(ctx)))
	e := audit.Event{At: s.now(), Actor: actor.Handle, Action: action, Slug: slug, Details: details}
	if err := s.rec.Record(ctx, e); err != nil {
		s.opts.Logger.ErrorContext(ctx, "audit record failed", "action", action, "slug", slug, "err", err)
	}
}

// Create creates an artifact with its first version, owned by actor.
func (s *Service) Create(ctx context.Context, actor Actor, req CreateRequest) (_ *Artifact, v *Version, err error) {
	ctx, span := s.span(ctx, "artifact.create", req.Slug)
	defer func() { s.published(ctx, publishCreate, v, err); versionAttrs(span, v); endSpan(span, err) }()
	return s.create(ctx, actor, req)
}

// create is Create without its span and count, for Import, which publishes
// through it under its own.
func (s *Service) create(ctx context.Context, actor Actor, req CreateRequest) (_ *Artifact, v *Version, err error) {
	if actor.Handle == "" {
		return nil, nil, Errorf(ErrForbidden, "an authenticated actor is required")
	}
	if err := checkSlug(actor, req.Slug); err != nil {
		return nil, nil, err
	}
	if err := ValidateSlug(req.Slug, s.opts.ReservedSlugs); err != nil {
		return nil, nil, err
	}
	if err := validateTexts(req.Name, req.Description, req.Label); err != nil {
		return nil, nil, err
	}
	if req.Visibility == "" {
		req.Visibility = s.opts.DefaultVisibility
	}
	vis, err := ParseVisibility(string(req.Visibility))
	if err != nil {
		return nil, nil, err
	}
	if err := ValidateMetadata(req.Metadata, s.opts.MaxMetadataPairs); err != nil {
		return nil, nil, err
	}
	if _, set := req.Metadata[MetaCSP]; set {
		if err := s.checkCSPOverride(); err != nil {
			return nil, nil, err
		}
	}
	if _, set := req.Metadata[MetaFrameAncestors]; set {
		if err := s.checkEmbedding(); err != nil {
			return nil, nil, err
		}
	}
	if req.Review {
		if err := s.checkReview(); err != nil {
			return nil, nil, err
		}
	}
	if len(req.Files) == 0 {
		return nil, nil, Errorf(ErrInvalidArgument, "at least one file is required")
	}
	for _, in := range req.Files {
		if in.Delete {
			return nil, nil, Errorf(ErrInvalidArgument, "cannot delete %q from a new artifact", in.Path)
		}
		if len(in.Edits) > 0 {
			return nil, nil, Errorf(ErrInvalidArgument, "cannot edit %q in a new artifact; send its content", in.Path)
		}
	}
	// Fail before streaming when the slug is taken; the store's unique
	// constraint is the real guard.
	if cur, err := s.store.Get(ctx, req.Slug); err == nil {
		return nil, nil, s.slugTaken(ctx, actor, cur)
	} else if CodeOf(err) != ErrNotFound.Code {
		return nil, nil, err
	}

	// Checked early to spare a doomed upload; the store re-checks.
	quota, err := s.quotaLeft(ctx, actor.Handle, actor.QuotaBytes)
	if err != nil {
		return nil, nil, err
	}

	now := s.now()
	a := &Artifact{
		Slug:        req.Slug,
		Name:        req.Name,
		Description: req.Description,
		OwnerHandle: actor.Handle,
		Visibility:  vis,
		Metadata:    maps.Clone(req.Metadata),
		Review:      req.Review,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if a.Metadata == nil {
		a.Metadata = map[string]string{}
	}
	v = &Version{Label: req.Label, CreatedBy: actor.Handle, CreatedAt: now}
	err = s.holdBlobs(ctx, func(put *[]string) error {
		files, size, err := s.buildFiles(ctx, nil, req.Files, quota, put)
		if err != nil {
			return err
		}
		v.Files, v.SizeBytes = files, size
		if a.Name == "" {
			a.Name = s.pageTitle(ctx, files)
		}
		return s.store.Create(ctx, a, v, actor.QuotaBytes)
	})
	if err != nil {
		return nil, nil, err
	}
	s.record(ctx, actor, audit.ArtifactCreate, a.Slug, versionDetails(v))
	got, err := s.store.Get(ctx, a.Slug)
	if err != nil {
		return nil, nil, err
	}
	v.Warnings = s.warnings(ctx, got, v.Files)
	return got, v, nil
}

// slugTaken names what holds the slug: a tombstone with the day it is freed,
// or the bin, which the caller can restore it from when they may see it.
func (s *Service) slugTaken(ctx context.Context, actor Actor, a *Artifact) error {
	switch {
	case a.PurgedAt != nil:
		return Errorf(ErrSlugTaken, "slug %q was purged and is free again after %s",
			a.Slug, a.PurgedAt.Add(s.opts.Tombstone).UTC().Format(time.DateOnly))
	case a.DeletedAt != nil && s.checkReadable(ctx, actor, a) == nil:
		return Errorf(ErrSlugTaken, "slug %q is in the bin; restore it with kazari restore %s or update_artifact restore: true",
			a.Slug, a.Slug)
	}
	return Errorf(ErrSlugTaken, "slug %q is already taken", a.Slug)
}

// holdBlobs runs fn under blobMu's read side. Every content reader is local
// (memory, a spilled bundle or a staged upload), so the hold is bounded by
// disk speed, not by a client. When fn fails, the blobs it noted in put are
// dropped, even if ctx ended, because no version charges them to anyone.
func (s *Service) holdBlobs(ctx context.Context, fn func(put *[]string) error) error {
	var put []string
	err := func() error {
		s.blobMu.RLock()
		defer s.blobMu.RUnlock()
		return fn(&put)
	}()
	if err != nil && len(put) > 0 {
		s.dropBlobs(context.WithoutCancel(ctx), put)
	}
	return err
}

func validateTexts(name, description, label string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if err := ValidateDescription(description); err != nil {
		return err
	}
	return ValidateLabel(label)
}

func versionDetails(v *Version) map[string]string {
	d := map[string]string{
		"version": strconv.Itoa(v.Number),
		"size":    strconv.FormatInt(v.SizeBytes, 10),
	}
	if v.Staged {
		d["staged"] = "true"
	}
	return d
}

// quotaLeft is nil when the owner has no quota.
func (s *Service) quotaLeft(ctx context.Context, owner string, quotaBytes int64) (*int64, error) {
	if quotaBytes <= 0 {
		return nil, nil
	}
	used, err := s.store.Usage(ctx, owner)
	if err != nil {
		return nil, err
	}
	left := quotaBytes - used
	return &left, nil
}

// ownerQuota is the quota a version of the artifact is charged against: the
// actor's own when it is the owner, else the owner's from the QuotaSource.
func (s *Service) ownerQuota(ctx context.Context, actor Actor, owner string) (int64, error) {
	if actor.Handle == owner {
		return actor.QuotaBytes, nil
	}
	return s.quotas.QuotaBytes(ctx, owner)
}

// Update changes fields and, unless req.Files is empty, adds a version of
// the latest files plus the changes; otherwise the version is nil. The
// visibility comes last, through SetVisibility; a request that only sets it
// changes nothing else.
func (s *Service) Update(ctx context.Context, actor Actor, req UpdateRequest) (a *Artifact, v *Version, err error) {
	ctx, span := s.span(ctx, "artifact.update", req.Slug)
	defer func() {
		if len(req.Files) > 0 {
			s.published(ctx, publishUpdate, v, err)
		}
		versionAttrs(span, v)
		endSpan(span, err)
	}()
	if req.Visibility == nil {
		return s.update(ctx, actor, req)
	}
	vis := string(*req.Visibility)
	if err := checkVisibility(vis); err != nil {
		return nil, nil, err
	}
	if !req.VisibilityOnly() {
		fields := req
		fields.Visibility = nil
		if _, v, err = s.update(ctx, actor, fields); err != nil {
			return nil, nil, err
		}
	}
	if a, err = s.SetVisibility(ctx, actor, req.Slug, vis); err != nil {
		return nil, nil, err
	}
	return a, v, nil
}

// update is Update without its span and count.
func (s *Service) update(ctx context.Context, actor Actor, req UpdateRequest) (*Artifact, *Version, error) {
	return s.change(ctx, actor, req, false)
}

// change is update, and for edit an Edit of the one file in req.Files: the
// version must build on the latest it read, and the edits must change the
// file.
func (s *Service) change(ctx context.Context, actor Actor, req UpdateRequest, edit bool) (_ *Artifact, v *Version, err error) {
	if err := checkSlug(actor, req.Slug); err != nil {
		return nil, nil, err
	}
	if err := ValidateLabel(req.Label); err != nil {
		return nil, nil, err
	}
	if req.Stage && len(req.Files) == 0 {
		return nil, nil, Errorf(ErrInvalidArgument, "stage adds a version without publishing it, so it needs files")
	}
	involved, err := s.involved(ctx, actor, req.Slug)
	if err != nil {
		return nil, nil, err
	}
	now := s.now()
	// The store calls apply on the row it writes, inside its transaction, so
	// a concurrent transfer or delete is neither lost nor ignored.
	var restoring bool
	apply := func(a *Artifact) error {
		restoring = a.DeletedAt != nil
		if err := s.checkWritable(actor, a, involved, req.Restore); err != nil {
			return err
		}
		// The sweep deletes versions past the number for whoever set it.
		if _, set := req.Metadata[MetaKeepVersions]; set && !mayDelete(actor, a) {
			return Errorf(ErrForbidden, "setting %s on %q needs the artifacts:delete scope or ownership, as deleting versions does",
				MetaKeepVersions, req.Slug)
		}
		if err := s.applyFields(a, req); err != nil {
			return err
		}
		a.DeletedAt = nil
		a.UpdatedAt = now
		return nil
	}

	if len(req.Files) == 0 {
		err := s.store.Update(ctx, req.Slug, actor.Handle, func(a *Artifact) error {
			if err := apply(a); err != nil {
				return err
			}
			if req.ExpectedVersion != 0 && req.ExpectedVersion != a.LatestVersion {
				return Errorf(ErrVersionConflict, "latest version is %d, expected %d", a.LatestVersion, req.ExpectedVersion)
			}
			// The mark would soft-delete the artifact again at the next sweep.
			if restoring && !req.KeepStale {
				a.StaleAt, a.ExpiresAt = nil, nil
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		s.recordUpdate(ctx, actor, req.Slug, nil, restoring)
		got, err := s.store.Get(ctx, req.Slug)
		if err != nil {
			return nil, nil, err
		}
		return got, nil, nil
	}

	// Check a first read so a doomed request uploads nothing; the store
	// repeats the checks in its transaction.
	a, err := s.store.Get(ctx, req.Slug)
	if err != nil {
		return nil, nil, err
	}
	if err := apply(a); err != nil {
		return nil, nil, err
	}
	if req.ExpectedVersion != 0 && req.ExpectedVersion != a.LatestVersion {
		return nil, nil, Errorf(ErrVersionConflict, "latest version is %d, expected %d", a.LatestVersion, req.ExpectedVersion)
	}
	expected := req.ExpectedVersion
	if edit && expected == 0 {
		expected = a.LatestVersion
	}
	baseNumber, err := baseVersion(a, req.BaseVersion, req.Stage)
	if err != nil {
		return nil, nil, err
	}
	base, err := s.versionFiles(ctx, a.Slug, baseNumber)
	if err != nil {
		return nil, nil, err
	}
	// Every version is charged to the owner, whoever adds it.
	quotaBytes, err := s.ownerQuota(ctx, actor, a.OwnerHandle)
	if err != nil {
		return nil, nil, err
	}
	quota, err := s.quotaLeft(ctx, a.OwnerHandle, quotaBytes)
	if err != nil {
		return nil, nil, err
	}
	latest := base
	if baseNumber != a.LatestVersion {
		if latest, err = s.versionFiles(ctx, a.Slug, a.LatestVersion); err != nil {
			return nil, nil, err
		}
	}
	inputs, edited, err := s.applyFileEdits(ctx, base, baseNumber, req.Files, edit)
	if err != nil {
		return nil, nil, err
	}
	v = &Version{Label: req.Label, CreatedBy: actor.Handle, CreatedAt: now, Staged: req.Stage, Edited: edited}
	err = s.holdBlobs(ctx, func(put *[]string) error {
		// The base may have been deleted since it was read, and its blobs
		// collected; from here on the collector waits for this hold.
		if baseNumber > 0 {
			if _, err := s.store.GetVersion(ctx, req.Slug, baseNumber); err != nil {
				return err
			}
		}
		files, size, err := s.buildFiles(ctx, base, inputs, quota, put)
		if err != nil {
			return err
		}
		if sameFiles(files, latest) {
			return errNoChange
		}
		v.Files, v.SizeBytes = files, size
		if v.Label == "" {
			v.Label = changeLabel(base, files)
		}
		return s.store.AddVersion(ctx, req.Slug, v, expected, quotaBytes, func(a *Artifact) error {
			if err := apply(a); err != nil {
				return err
			}
			if _, err := baseVersion(a, req.BaseVersion, req.Stage); err != nil {
				return err
			}
			if !req.KeepStale {
				a.StaleAt, a.ExpiresAt = nil, nil
			}
			return nil
		})
	})
	if errors.Is(err, errNoChange) {
		got, uv, err := s.unchanged(ctx, actor, req)
		if uv != nil {
			uv.Edited = edited
		}
		return got, uv, err
	}
	if err != nil {
		return nil, nil, err
	}
	s.recordUpdate(ctx, actor, req.Slug, v, restoring)
	got, err := s.store.Get(ctx, req.Slug)
	if err != nil {
		return nil, nil, err
	}
	got = s.pruneNew(ctx, actor.Handle, got)
	v.Warnings = s.warnings(ctx, got, v.Files)
	if s.opts.OnVersion != nil {
		s.opts.OnVersion(ctx, req.Slug, v.Number)
	}
	return got, v, nil
}

// errNoChange from buildFiles' caller means the files equal the latest
// version's: no version is added.
var errNoChange = errors.New("artifact: files unchanged")

// unchanged applies req's fields without its files, which match the latest
// version, and returns that version marked Unchanged.
func (s *Service) unchanged(ctx context.Context, actor Actor, req UpdateRequest) (*Artifact, *Version, error) {
	fields := req
	fields.Files = nil
	var got *Artifact
	var err error
	if req.Name == nil && req.Description == nil && len(req.Metadata) == 0 && req.Review == nil && !req.Restore {
		got, err = s.store.Get(ctx, req.Slug)
	} else {
		got, _, err = s.update(ctx, actor, fields)
	}
	if err != nil {
		return nil, nil, err
	}
	v, err := s.store.GetVersion(ctx, got.Slug, got.LatestVersion)
	if err != nil {
		return nil, nil, err
	}
	v.Unchanged = true
	v.Warnings = s.warnings(ctx, got, v.Files)
	return got, v, nil
}

func (s *Service) versionFiles(ctx context.Context, slug string, number int) (map[string]File, error) {
	files := map[string]File{}
	if number <= 0 {
		return files, nil
	}
	v, err := s.store.GetVersion(ctx, slug, number)
	if err != nil {
		return nil, err
	}
	for _, f := range v.Files {
		files[f.Path] = f
	}
	return files, nil
}

func sameFiles(files []File, latest map[string]File) bool {
	if len(files) != len(latest) {
		return false
	}
	for _, f := range files {
		if l, ok := latest[f.Path]; !ok || l.Hash != f.Hash || l.ContentType != f.ContentType {
			return false
		}
	}
	return true
}

// changeLabel names what a version changed from its base, for a version
// added without a label: "+logo.png ~index.html -old.css".
func changeLabel(base map[string]File, files []File) string {
	var parts []string
	now := make(map[string]bool, len(files))
	for _, f := range files {
		now[f.Path] = true
		switch b, ok := base[f.Path]; {
		case !ok:
			parts = append(parts, "+"+f.Path)
		case b.Hash != f.Hash || b.ContentType != f.ContentType:
			parts = append(parts, "~"+f.Path)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(base)) {
		if !now[p] {
			parts = append(parts, "-"+p)
		}
	}
	return summarize(parts, LabelMaxBytes)
}

// summarize joins parts with spaces within maxBytes, ending "and N more"
// when they do not all fit.
func summarize(parts []string, maxBytes int) string {
	var b strings.Builder
	for i, p := range parts {
		more := ""
		if left := len(parts) - i - 1; left > 0 {
			more = fmt.Sprintf(" and %d more", left)
		}
		if b.Len()+1+len(p)+len(more) > maxBytes && i > 0 {
			fmt.Fprintf(&b, " and %d more", len(parts)-i)
			break
		}
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(truncate(p, maxBytes-len(more)-1))
	}
	return b.String()
}

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// baseVersion is the version a change builds on. Without one named, it is
// the latest, unless an earlier version is published and the change would
// be: it would then quietly publish what the latest holds, a staged version
// or one rolled back from. A staged change publishes nothing, so it builds
// on the latest.
func baseVersion(a *Artifact, requested int, stage bool) (int, error) {
	if requested < 0 || requested > a.LatestVersion {
		return 0, Errorf(ErrVersionNotFound, "%s has no version %d; its latest is %d", a.Slug, requested, a.LatestVersion)
	}
	if requested > 0 {
		return requested, nil
	}
	if !stage && a.PublishedVersion != 0 && a.PublishedVersion != a.LatestVersion {
		return 0, Errorf(ErrPublishedNotLatest,
			"version %d of %s is published but the latest is %d, staged or rolled back from, so building on the latest "+
				"would publish it; set base_version to %d to change the published version, to %d to build on the latest "+
				"and publish both, or stage to add to the latest without publishing",
			a.PublishedVersion, a.Slug, a.LatestVersion, a.PublishedVersion, a.LatestVersion)
	}
	return a.LatestVersion, nil
}

func (s *Service) recordUpdate(ctx context.Context, actor Actor, slug string, v *Version, restored bool) {
	if restored {
		s.record(ctx, actor, audit.ArtifactRestore, slug, nil)
	}
	var details map[string]string
	if v != nil {
		details = versionDetails(v)
	}
	s.record(ctx, actor, audit.ArtifactUpdate, slug, details)
}

func (s *Service) applyFields(a *Artifact, req UpdateRequest) error {
	if req.Name != nil {
		if err := ValidateName(*req.Name); err != nil {
			return err
		}
		a.Name = *req.Name
	}
	if req.Description != nil {
		if err := ValidateDescription(*req.Description); err != nil {
			return err
		}
		a.Description = *req.Description
	}
	if req.Review != nil {
		if *req.Review {
			if err := s.checkReview(); err != nil {
				return err
			}
		}
		a.Review = *req.Review
	}
	if len(req.Metadata) > 0 {
		m := maps.Clone(a.Metadata)
		if m == nil {
			m = map[string]string{}
		}
		for k, v := range req.Metadata {
			if v == nil {
				delete(m, k)
				continue
			}
			if k == MetaCSP {
				if err := s.checkCSPOverride(); err != nil {
					return err
				}
			}
			if k == MetaFrameAncestors {
				if err := s.checkEmbedding(); err != nil {
					return err
				}
			}
			m[k] = *v
		}
		if err := ValidateMetadata(m, s.opts.MaxMetadataPairs); err != nil {
			return err
		}
		a.Metadata = m
	}
	return nil
}

// mayDelete reports whether actor may delete for good on a: any admin, the
// owner, or a credential with artifacts:delete. Marking stale and deleting
// versions take it on top of the write policy.
func mayDelete(actor Actor, a *Artifact) bool {
	return actor.Admin || actor.CanDelete || actor.Handle == a.OwnerHandle
}

// checkCSPOverride refuses kazari.csp where the instance ignores it, so a
// caller is not told it worked.
func (s *Service) checkCSPOverride() error {
	if s.opts.AllowCSPOverride {
		return nil
	}
	return Errorf(ErrInvalidMetadata, "this instance does not allow %s, so it would be ignored; ship the "+
		"resources as files of the artifact instead", MetaCSP)
}

// checkReview refuses to turn review on where the instance keeps no
// comments, so a page is not left waiting for a layer that never comes.
func (s *Service) checkReview() error {
	if s.opts.Review {
		return nil
	}
	return Errorf(ErrInvalidArgument, "comments are turned off on this instance, so review cannot be turned on for a page")
}

// checkEmbedding refuses kazari.frame_ancestors where the instance ignores
// it, as checkCSPOverride does.
func (s *Service) checkEmbedding() error {
	if s.opts.AllowEmbedding {
		return nil
	}
	return Errorf(ErrInvalidMetadata, "this instance does not allow %s, so it would be ignored: its pages open in no "+
		"frame but those the instance policy names", MetaFrameAncestors)
}

// checkWritable applies, in order, the lifecycle, the visibility and the
// write policy: what an actor cannot read it cannot change either, so an
// offline artifact is ErrNotFound to anyone outside it under either policy.
func (s *Service) checkWritable(actor Actor, a *Artifact, involved, allowDeleted bool) error {
	if a.PurgedAt != nil {
		return ErrGone
	}
	if !canRead(actor, a, involved) {
		return ErrNotFound
	}
	if a.DeletedAt != nil && !allowDeleted {
		if !s.canWrite(actor, a) {
			return ErrNotFound
		}
		return Errorf(ErrNotFound, "%s is in the bin; restore it with kazari restore %s, update_artifact restore: true "+
			"or an update with restore: true", a.Slug, a.Slug)
	}
	if !s.canWrite(actor, a) {
		return ErrForbidden
	}
	return nil
}

// errUnchanged from a change func skips the write and the audit event.
var errUnchanged = errors.New("artifact: unchanged")

// modify runs checkWritable and change on the current row inside the
// store's transaction, then records action with change's details.
func (s *Service) modify(ctx context.Context, actor Actor, slug string, allowDeleted bool, action string,
	change func(a *Artifact) (map[string]string, error)) (*Artifact, error) {
	if err := checkSlug(actor, slug); err != nil {
		return nil, err
	}
	involved, err := s.involved(ctx, actor, slug)
	if err != nil {
		return nil, err
	}
	by := actor.Handle
	if actor.Operator {
		by = ""
	}
	var details map[string]string
	err = s.store.Update(ctx, slug, by, func(a *Artifact) error {
		if err := s.checkWritable(actor, a, involved, allowDeleted); err != nil {
			return err
		}
		d, err := change(a)
		if err != nil {
			return err
		}
		details = d
		a.UpdatedAt = s.now()
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.record(ctx, actor, action, slug, details)
	got, err := s.store.Get(ctx, slug)
	if err != nil {
		return nil, fmt.Errorf("artifact: reload %s: %w", slug, err)
	}
	return got, nil
}

// File returns a version's file at path, and false when it has none.
func (s *Service) File(ctx context.Context, versionID int64, path string) (File, bool, error) {
	f, err := s.store.File(ctx, versionID, path)
	if errors.Is(err, ErrNotFound) {
		return File{}, false, nil
	}
	if err != nil {
		return File{}, false, err
	}
	return *f, true, nil
}
