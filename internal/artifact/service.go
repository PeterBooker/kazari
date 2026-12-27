package artifact

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/lru"
)

const (
	WriteShared = "shared" // any authenticated actor may change any artifact
	WriteOwner  = "owner"  // only the owner and admins
)

const (
	DefaultMaxVersionBytes = 50 << 20
	DefaultMaxFileBytes    = 25 << 20
	DefaultBlobGrace       = time.Hour
	// DefaultOrphanAge is the margin for a writer outside blobMu; it costs
	// only a day of a crashed publish's disk.
	DefaultOrphanAge       = 24 * time.Hour
	DefaultShareLinkTTL    = 7 * 24 * time.Hour
	DefaultMaxShareLinkTTL = 90 * 24 * time.Hour
)

const gcBatch = 1000

// OrphanSweepInterval is long because each sweep reads every blob directory.
const OrphanSweepInterval = 24 * time.Hour

// Passwords is implemented by user.Service.
type Passwords interface {
	HashPassword(ctx context.Context, password string) (string, error)
	VerifyPassword(ctx context.Context, hash, password string) (bool, error)
}

// QuotaSource answers a user's storage quota, 0 meaning unlimited.
type QuotaSource interface {
	QuotaBytes(ctx context.Context, handle string) (int64, error)
}

// BlobStore is what the service needs of blob.FS; tests wrap it to park a
// publish or count reads.
type BlobStore interface {
	Put(ctx context.Context, r io.Reader) (hash string, size int64, err error)
	Open(ctx context.Context, hash string) (io.ReadSeekCloser, error)
	Delete(ctx context.Context, hash string) error
	List(ctx context.Context) iter.Seq2[blob.Info, error]
}

type NoQuotas struct{}

func (NoQuotas) QuotaBytes(context.Context, string) (int64, error) { return 0, nil }

// Options: zero values get the Default* values.
type Options struct {
	Limits
	MaxMetadataPairs int
	ReservedSlugs    []string
	Lifecycle
	BlobGrace   time.Duration // how long an unreferenced blob survives GC
	OrphanAge   time.Duration // age before an unrecorded stored file is swept
	WritePolicy string        // WriteShared (default) or WriteOwner
	// DefaultVisibility defaults to Public.
	DefaultVisibility Visibility
	// MaxShareLinkTTL caps a share link's lifetime; links created without one
	// live DefaultShareLinkTTL, or this when shorter.
	MaxShareLinkTTL time.Duration
	// CSP is the instance policy the post-publish checks hold pages against;
	// AllowCSPOverride adds an artifact's kazari.csp, as serving does.
	CSP              string
	AllowCSPOverride bool
	// AllowEmbedding permits kazari.frame_ancestors; otherwise setting it is refused.
	AllowEmbedding bool
	// CheckCacheEntries and CheckCacheBytes bound the check cache.
	CheckCacheEntries int
	CheckCacheBytes   int64
	// Pages takes the snapshots Import publishes; nil disables Import.
	Pages PageSource
	// Passwords checks share-link passwords; nil refuses a link with one.
	Passwords Passwords
	// Review says the instance keeps comments; without it review cannot be
	// turned on and a share link cannot carry the right to comment.
	Review bool
	// OnVersion is told of every stored version, staged or published, of an
	// artifact that had one, so comments on it are looked for in it.
	OnVersion func(ctx context.Context, slug string, version int)
	Now       func() time.Time
	Logger    *slog.Logger // what fails without failing the operation; default slog.Default()
	Telemetry instrument.Providers
}

func (o Options) withDefaults() Options {
	o.Limits = o.Limits.WithDefaults()
	if o.MaxMetadataPairs <= 0 {
		o.MaxMetadataPairs = DefaultMaxPairs
	}
	d := DefaultLifecycle()
	if o.DefaultGrace <= 0 {
		o.DefaultGrace = d.DefaultGrace
	}
	if o.Retention <= 0 {
		o.Retention = d.Retention
	}
	if o.Tombstone <= 0 {
		o.Tombstone = d.Tombstone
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

// Service is safe for concurrent use; the store resolves races.
type Service struct {
	store  *Store
	blobs  BlobStore
	quotas QuotaSource
	rec    audit.Recorder
	opts   Options

	tracer         trace.Tracer
	m              metrics
	refs           *lru.Cache[refKey, []reference]
	rules          *lru.Cache[string, ruleCheck]
	headerWarnings *lru.Cache[string, []string]

	// blobMu orders publishes against the garbage collector: a Put of stored
	// content writes nothing, so the blob looks unreferenced until its version
	// commits. Publishes hold the read side over that window; CollectGarbage,
	// SweepOrphans and a failed publish's cleanup the write side.
	blobMu sync.RWMutex

	orphanMu     sync.Mutex
	orphansSwept time.Time

	// gcBatch is gcBatch but in tests, which need several batches of a few blobs.
	gcBatch int
}

// New prepares the statements that serve a page on d, which closes them. A
// nil rec discards audit events. quotas gives the owner's quota when another
// member adds a version under WriteShared.
func New(d *db.DB, blobs BlobStore, quotas QuotaSource, rec audit.Recorder, opts Options) (*Service, error) {
	if quotas == nil {
		// Versions by other members would go uncharged.
		panic("artifact: New needs a QuotaSource; NoQuotas for none")
	}
	st, err := NewStore(context.Background(), d)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		rec = audit.Nop{}
	}
	meter := opts.Telemetry.Meter(scope)
	opts = opts.withDefaults()
	s := &Service{store: st, blobs: blobs, quotas: quotas, rec: rec, opts: opts,
		tracer: opts.Telemetry.Tracer(scope), m: newMetrics(meter), refs: lru.New[refKey, []reference](opts.CheckCacheEntries, opts.CheckCacheBytes),
		rules:          lru.New[string, ruleCheck](ruleCacheEntries, ruleCacheBytes),
		headerWarnings: lru.New[string, []string](headerCacheEntries, headerCacheBytes), gcBatch: gcBatch}
	s.observeCensus(meter)
	return s, nil
}

func (s *Service) now() time.Time { return s.opts.Now().UTC() }

// canWrite: a lock narrows the shared policy to what the owner policy allows.
func (s *Service) canWrite(actor Actor, a *Artifact) bool {
	if s.opts.WritePolicy == WriteShared && !a.Locked {
		return true
	}
	return actor.Admin || actor.Handle == a.OwnerHandle
}

// checkLock refuses a lock or an unlock from anyone but the owner and admins,
// so another writer can neither shut the owner out nor open the artifact up.
func checkLock(actor Actor, a *Artifact, locked *bool) error {
	if locked == nil || actor.Admin || actor.Handle == a.OwnerHandle {
		return nil
	}
	return Errorf(ErrForbidden, "only the owner of %q, %s, or an admin can lock or unlock it", a.Slug, a.OwnerHandle)
}

// canRead: a private artifact is seen only by admins and the owner, and an
// offline one (unpublished or soft-deleted) also by those involved, as in the
// listing.
func canRead(actor Actor, a *Artifact, involved bool) bool {
	if actor.Admin || (actor.Handle != "" && actor.Handle == a.OwnerHandle) {
		return true
	}
	if a.Visibility == Private {
		return false
	}
	return (a.UnpublishedAt == nil && a.DeletedAt == nil) || involved
}

// involved is asked before the store's transaction: actor rows only grow, so
// an earlier answer never allows what a current one would refuse.
func (s *Service) involved(ctx context.Context, actor Actor, slug string) (bool, error) {
	if actor.Admin || actor.Handle == "" {
		return false, nil
	}
	return s.store.Involved(ctx, slug, actor.Handle)
}

// record logs a failure rather than returning it: the change has happened.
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

func (s *Service) Create(ctx context.Context, actor Actor, req CreateRequest) (_ *Artifact, v *Version, err error) {
	ctx, span := s.span(ctx, "artifact.create", req.Slug)
	defer func() { s.published(ctx, publishCreate, v, err); versionAttrs(span, v); endSpan(span, err) }()
	return s.create(ctx, actor, req)
}

// create is Create without its span and count; Import has its own.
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
		Locked:      req.Locked,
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
	// The version is stored: a request that ends now still gets its audit row and its answer.
	ctx = context.WithoutCancel(ctx)
	s.record(ctx, actor, audit.ArtifactCreate, a.Slug, versionDetails(v))
	got, err := s.store.Get(ctx, a.Slug)
	if err != nil {
		return nil, nil, err
	}
	v.Warnings = s.warnings(ctx, got, v.Files)
	return got, v, nil
}

func (s *Service) slugTaken(ctx context.Context, actor Actor, a *Artifact) error {
	switch {
	case a.PurgedAt != nil:
		return Errorf(ErrSlugTaken, "slug %q was purged and is free again after %s",
			a.Slug, a.PurgedAt.Add(s.opts.Tombstone.Std()).UTC().Format(time.DateOnly))
	case a.DeletedAt != nil && s.checkReadable(ctx, actor, a) == nil:
		return Errorf(ErrSlugTaken, "slug %q is in the bin; restore it with kazari restore %s or update_artifact restore: true",
			a.Slug, a.Slug)
	}
	return Errorf(ErrSlugTaken, "slug %q is already taken", a.Slug)
}

// holdBlobs runs fn under blobMu's read side; content readers are local, so
// the hold is bounded by disk speed, not a client. When fn fails, the blobs
// in put are dropped even if ctx ended, since no version charges them.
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

func (s *Service) ownerQuota(ctx context.Context, actor Actor, owner string) (int64, error) {
	if actor.Handle == owner {
		return actor.QuotaBytes, nil
	}
	return s.quotas.QuotaBytes(ctx, owner)
}

// Update adds a version unless req.Files is empty, else the version is nil.
// Locked is applied with the other fields, or through SetLocked when it is all
// that changes; visibility comes last, through SetVisibility.
func (s *Service) Update(ctx context.Context, actor Actor, req UpdateRequest) (a *Artifact, v *Version, err error) {
	ctx, span := s.span(ctx, "artifact.update", req.Slug)
	defer func() {
		if len(req.Files) > 0 {
			s.published(ctx, publishUpdate, v, err)
		}
		versionAttrs(span, v)
		endSpan(span, err)
	}()
	if req.Visibility == nil && req.Locked == nil {
		return s.update(ctx, actor, req)
	}
	if req.Visibility != nil {
		if err := checkVisibility(string(*req.Visibility)); err != nil {
			return nil, nil, err
		}
	}
	switch {
	case !req.AccessOnly():
		fields := req
		fields.Visibility = nil
		if a, v, err = s.update(ctx, actor, fields); err != nil {
			return nil, nil, err
		}
		if req.Locked != nil {
			s.record(ctx, actor, audit.ArtifactLock, req.Slug, lockDetails(*req.Locked))
		}
	case req.Locked != nil:
		if a, err = s.SetLocked(ctx, actor, req.Slug, *req.Locked); err != nil {
			return nil, nil, err
		}
	}
	if req.Visibility == nil {
		return a, v, nil
	}
	if a != nil {
		// Half of the request is stored: the other half is not left out because the request ended.
		ctx = context.WithoutCancel(ctx)
	}
	if a, err = s.SetVisibility(ctx, actor, req.Slug, string(*req.Visibility)); err != nil {
		return nil, nil, err
	}
	return a, v, nil
}

func (s *Service) update(ctx context.Context, actor Actor, req UpdateRequest) (*Artifact, *Version, error) {
	return s.change(ctx, actor, req, false)
}

// change is update, and for edit an Edit of the one file in req.Files, which
// must change the file.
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
	// Runs inside the store's transaction so a concurrent transfer or delete
	// is neither lost nor ignored.
	var restoring bool
	apply := func(a *Artifact) error {
		restoring = a.DeletedAt != nil
		if err := s.checkWritable(actor, a, involved, req.Restore); err != nil {
			return err
		}
		if err := checkLock(actor, a, req.Locked); err != nil {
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
	b, err := s.readBase(ctx, actor, req, apply)
	if err != nil {
		return nil, nil, err
	}
	v = &Version{CreatedBy: actor.Handle, CreatedAt: now, Staged: req.Stage}
	inputs := req.Files
	var same *Artifact
	var lost []string
	err = s.holdBlobs(ctx, func(put *[]string) error {
		for attempt := 1; ; attempt++ {
			// The base may have been deleted since it was read, and its blobs
			// collected; from here on the collector waits for this hold.
			if attempt == 1 && b.number > 0 {
				if _, err := s.store.GetVersion(ctx, req.Slug, b.number); err != nil {
					return err
				}
			}
			edits, edited, err := s.applyFileEdits(ctx, b.files, b.number, inputs, edit)
			if err != nil {
				return err
			}
			files, size, err := s.buildFiles(ctx, b.files, edits, b.quota, put)
			if err != nil {
				return err
			}
			if sameFiles(files, b.latestFiles) {
				var published bool
				if published, err = s.applyUnchanged(ctx, actor, req, b.latest, apply); err == nil {
					var uv *Version
					if same, uv, err = s.unchanged(ctx, actor, req, b.latest, published, restoring); err != nil {
						return err
					}
					uv.Edited = edited
					v = uv
					return errNoChange
				}
			} else {
				v.Files, v.SizeBytes, v.Edited = files, size, edited
				if v.Label = req.Label; v.Label == "" {
					v.Label = changeLabel(b.files, files)
				}
				// An update on a named base is that version and its inputs whatever
				// landed since, so it expects only what the caller asked for.
				expected := b.latest
				if req.BaseVersion != 0 && !edit {
					expected = req.ExpectedVersion
				}
				err = s.store.AddVersion(ctx, req.Slug, v, expected, b.quotaBytes, func(a *Artifact) error {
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
			}
			// A version landed since the read: the caller asked to be told, or
			// the change is built again on what is the latest now.
			if !errors.Is(err, ErrVersionConflict) || req.ExpectedVersion != 0 {
				if err == nil && attempt > 1 {
					lost = unusedBlobs(*put, v.Files)
				}
				return err
			}
			if attempt == changeAttempts {
				return Errorf(ErrVersionConflict, "other versions kept landing while this one was built; send the request again")
			}
			if edit {
				s.m.editRetries.Add(ctx, 1)
			}
			inputs = storedInputs(inputs, files)
			if b, err = s.readBase(ctx, actor, req, apply); err != nil {
				return err
			}
		}
	})
	if errors.Is(err, errNoChange) {
		return same, v, nil
	}
	if err != nil {
		return nil, nil, err
	}
	// The version is stored: a request that ends now still gets its audit row, and its comments placed.
	ctx = context.WithoutCancel(ctx)
	if len(lost) > 0 {
		s.dropBlobs(ctx, lost)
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

// changeAttempts is how often a change is built: versions that keep landing
// while it writes end it with ErrVersionConflict.
const changeAttempts = 3

// versionBase is what a new version is built on, as one read found it.
type versionBase struct {
	latest      int // the write expects it still to be the latest
	number      int
	files       map[string]File
	latestFiles map[string]File // what a new version must differ from
	quotaBytes  int64
	quota       *int64
}

func (s *Service) readBase(ctx context.Context, actor Actor, req UpdateRequest, apply func(*Artifact) error) (versionBase, error) {
	a, err := s.store.Get(ctx, req.Slug)
	if err != nil {
		return versionBase{}, err
	}
	if err := apply(a); err != nil {
		return versionBase{}, err
	}
	if req.ExpectedVersion != 0 && req.ExpectedVersion != a.LatestVersion {
		return versionBase{}, Errorf(ErrVersionConflict, "latest version is %d, expected %d", a.LatestVersion, req.ExpectedVersion)
	}
	b := versionBase{latest: a.LatestVersion}
	if b.number, err = baseVersion(a, req.BaseVersion, req.Stage); err != nil {
		return versionBase{}, err
	}
	if b.files, err = s.versionFiles(ctx, a.Slug, b.number); err != nil {
		return versionBase{}, err
	}
	// Every version is charged to the owner, whoever adds it.
	if b.quotaBytes, err = s.ownerQuota(ctx, actor, a.OwnerHandle); err != nil {
		return versionBase{}, err
	}
	if b.quota, err = s.quotaLeft(ctx, a.OwnerHandle, b.quotaBytes); err != nil {
		return versionBase{}, err
	}
	b.latestFiles = b.files
	if b.number != a.LatestVersion {
		if b.latestFiles, err = s.versionFiles(ctx, a.Slug, a.LatestVersion); err != nil {
			return versionBase{}, err
		}
	}
	return b, nil
}

// storedInputs is inputs for another attempt: content is read once, so an
// input with content carries the file the attempt that built files stored.
func storedInputs(inputs []FileInput, files []File) []FileInput {
	byPath := make(map[string]File, len(files))
	for _, f := range files {
		byPath[f.Path] = f
	}
	out := slices.Clone(inputs)
	for i := range out {
		in := &out[i]
		if in.Delete || len(in.Edits) > 0 || in.stored != nil {
			continue
		}
		p, _ := ValidatePath(in.Path)
		f := byPath[p]
		// Whose upload it is depends on the base it lands on.
		f.UploadedBy = ""
		in.stored = &f
	}
	return out
}

// unusedBlobs is what put holds that files do not: blobs stored by an attempt
// whose version was not written.
func unusedBlobs(put []string, files []File) []string {
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		seen[f.Hash] = true
	}
	var out []string
	for _, h := range put {
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

// errNoChange: the files equal the latest version's, so none is added.
var errNoChange = errors.New("artifact: files unchanged")

func (r UpdateRequest) hasFields() bool {
	return r.Name != nil || r.Description != nil || len(r.Metadata) > 0 || r.Review != nil || r.Locked != nil || r.Restore
}

// applyUnchanged writes an update whose files match version latest, under
// the checks a new version gets in its transaction: ErrVersionConflict when
// that is no longer the latest, and a publish or rollback since the first read
// answers as it does for changed files. Unless req stages, a new version would
// have been published, so latest is, and the page serves what req sent. It
// reports whether it published.
func (s *Service) applyUnchanged(ctx context.Context, actor Actor, req UpdateRequest, latest int,
	apply func(a *Artifact) error) (published bool, err error) {
	err = s.store.Update(ctx, req.Slug, actor.Handle, func(a *Artifact) error {
		restoring := a.DeletedAt != nil
		if err := apply(a); err != nil {
			return err
		}
		if a.LatestVersion != latest {
			return Errorf(ErrVersionConflict, "latest version is %d, expected %d", a.LatestVersion, latest)
		}
		if _, err := baseVersion(a, req.BaseVersion, req.Stage); err != nil {
			return err
		}
		published = !req.Stage && a.PublishedVersion != latest
		if !published && !req.hasFields() {
			return errUnchanged
		}
		if published {
			a.PublishedVersion = latest
		}
		// A publish ends the grace period as a new version does; after a
		// restore the mark would soft-delete the artifact at the next sweep.
		if (published || restoring) && !req.KeepStale {
			a.StaleAt, a.ExpiresAt = nil, nil
		}
		return nil
	})
	if errors.Is(err, errUnchanged) {
		return false, nil
	}
	return published, err
}

// unchanged is what applyUnchanged did: version latest, Unchanged unless it
// was published.
func (s *Service) unchanged(ctx context.Context, actor Actor, req UpdateRequest, latest int, published, restored bool) (*Artifact, *Version, error) {
	if req.hasFields() {
		s.recordUpdate(ctx, actor, req.Slug, nil, restored)
	}
	if published {
		s.record(ctx, actor, audit.ArtifactPublish, req.Slug, map[string]string{"version": strconv.Itoa(latest)})
	}
	got, err := s.store.Get(ctx, req.Slug)
	if err != nil {
		return nil, nil, err
	}
	v, err := s.store.GetVersion(ctx, got.Slug, latest)
	if err != nil {
		return nil, nil, err
	}
	v.Unchanged = !published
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

// changeLabel is the default label: "+logo.png ~index.html -old.css".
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

// summarize ends with "and N more" when parts do not fit in maxBytes.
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

// baseVersion defaults to the latest, except when an earlier version is
// published and the change would be: it would quietly publish what the latest
// holds (a staged or rolled-back-from version). A staged change publishes
// nothing, so it builds on the latest.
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
	if req.Locked != nil {
		a.Locked = *req.Locked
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

// mayDelete is needed on top of the write policy to mark stale or delete versions.
func mayDelete(actor Actor, a *Artifact) bool {
	return actor.Admin || actor.CanDelete || actor.Handle == a.OwnerHandle
}

// checkCSPOverride refuses kazari.csp where it would be ignored, so a caller
// is not told it worked.
func (s *Service) checkCSPOverride() error {
	if s.opts.AllowCSPOverride {
		return nil
	}
	return Errorf(ErrInvalidMetadata, "this instance does not allow %s, so it would be ignored; ship the "+
		"resources as files of the artifact instead", MetaCSP)
}

// checkReview refuses review where comments are off, so a page does not wait
// for a layer that never comes.
func (s *Service) checkReview() error {
	if s.opts.Review {
		return nil
	}
	return Errorf(ErrInvalidArgument, "comments are turned off on this instance, so review cannot be turned on for a page")
}

func (s *Service) checkEmbedding() error {
	if s.opts.AllowEmbedding {
		return nil
	}
	return Errorf(ErrInvalidMetadata, "this instance does not allow %s, so it would be ignored: its pages open in no "+
		"frame but those the instance policy names", MetaFrameAncestors)
}

// checkWritable: what an actor cannot read it cannot change either, so an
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
		if a.Locked && s.opts.WritePolicy == WriteShared {
			return Errorf(ErrForbidden, "%s is locked: only its owner, %s, or an admin can change it", a.Slug, a.OwnerHandle)
		}
		return ErrForbidden
	}
	return nil
}

var errUnchanged = errors.New("artifact: unchanged")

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
