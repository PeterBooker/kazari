package artifact

import (
	"context"
	"time"
)

// Store is the persistence contract of artifacts and their versions,
// checked by storetest.Run. Each method owns its transaction. Users are
// named by handle, and the caller passes the time so the store never reads
// the clock.
type Store interface {
	// Create inserts a with its first version (setting v.ID, v.Number = 1,
	// and the UploadedBy of each file without one to v.CreatedBy),
	// the blob rows and the owner's actor row. ErrSlugTaken also covers
	// tombstones. ErrQuotaExceeded, with nothing written, when quota > 0 and
	// the owner's usage plus v's would exceed it (see Usage).
	Create(ctx context.Context, a *Artifact, v *Version, quota int64) error

	// Get returns tombstones too, or ErrNotFound.
	Get(ctx context.Context, slug string) (*Artifact, error)

	// GetVersion returns the version with its Files, or ErrVersionNotFound,
	// whose message says when the version was deleted.
	GetVersion(ctx context.Context, slug string, number int) (*Version, error)

	// ListVersions returns newest first, without Files.
	ListVersions(ctx context.Context, slug string) ([]Version, error)

	// AddVersion calls fn on the current row and, when it returns nil, inserts
	// v (setting v.ID and v.Number = latest+1, and UploadedBy as Create does), publishes it unless v.Staged,
	// writes what fn
	// may change (name, description, visibility, metadata, the stale, expires,
	// unpublished and deleted times, updated_at), records the blobs and marks
	// v.CreatedBy an updater, in one transaction. Nothing is written on an
	// error from fn (returned as is), on ErrVersionConflict when expected != 0
	// is not the latest number, or on a quota failure as for Create.
	AddVersion(ctx context.Context, slug string, v *Version, expected int, quota int64, fn func(a *Artifact) error) error

	// DeleteVersions calls fn on the current row and its versions (newest
	// first, without Files) and, when it returns nil, deletes the versions
	// whose numbers fn returned with their file rows, in one transaction, and
	// returns those numbers. The blobs stay for the garbage collector. The
	// published and the latest version are never deleted: ErrInvalidArgument,
	// and ErrVersionNotFound for a number without a version, with nothing
	// written, as on an error from fn, which is returned as is.
	DeleteVersions(ctx context.Context, slug string, fn func(a *Artifact, vs []Version) ([]int, error)) ([]int, error)

	// Update calls fn on the current row and, when it returns nil, writes its
	// mutable fields (including OwnerHandle and PublishedVersion), clears
	// Staged on the published version and marks `by` an updater unless
	// empty, in one transaction, so fields fn leaves alone keep concurrent
	// changes. An error from fn writes nothing.
	Update(ctx context.Context, slug, by string, fn func(a *Artifact) error) error

	// TransferOwned gives every artifact from owns, soft-deleted ones
	// included and tombstones not, to the handle to, sets their updated_at
	// to at and marks `by` an updater unless empty, in one transaction. It
	// returns the slugs moved, sorted. ErrInvalidArgument for an unknown
	// handle, with nothing written.
	TransferOwned(ctx context.Context, from, to, by string, at time.Time) ([]string, error)

	// Involved reports whether the handle created or updated the artifact
	// (the actor rows behind ListQuery.Mine); false for an unknown slug or
	// handle.
	Involved(ctx context.Context, slug, handle string) (bool, error)

	// List never lists tombstones.
	List(ctx context.Context, q ListQuery) (ListPage, error)

	// ResolvePublished includes the lifecycle times so the caller can choose
	// between 404 and 410 and the version's HeadersHash, and leaves
	// LatestVersion 0. ErrNotFound only when no row exists at all.
	ResolvePublished(ctx context.Context, slug string) (*Published, error)

	// ResolveVersion is ResolvePublished for one version number, with
	// LatestVersion set; a number below the latest without a version has
	// VersionDeleted set. ErrVersionNotFound for any other number the
	// artifact has no version for.
	ResolveVersion(ctx context.Context, slug string, number int) (*Published, error)

	// Files returns the version's files sorted by path.
	Files(ctx context.Context, versionID int64) ([]File, error)

	// File returns the version's file at path, matched exactly, or
	// ErrNotFound.
	File(ctx context.Context, versionID int64, path string) (*File, error)

	// FileOrigin looks up the version's file at path and its UploadedBy.
	// ErrNotFound when the version has no such file.
	FileOrigin(ctx context.Context, versionID int64, path string) (*FileOrigin, error)

	// Usage sums every version of the handle's artifacts: its size plus
	// FileChargeBytes for each of its files.
	Usage(ctx context.Context, ownerHandle string) (int64, error)

	// The sweep's queries, oldest first; each excludes later states.
	ListExpired(ctx context.Context, now time.Time) ([]Artifact, error)          // expires_at <= now, not deleted
	ListRetentionDue(ctx context.Context, before time.Time) ([]Artifact, error)  // deleted_at <= before, not purged
	ListTombstonesDue(ctx context.Context, before time.Time) ([]Artifact, error) // purged_at <= before

	// ListKeepVersions returns the artifacts whose metadata sets
	// MetaKeepVersions, neither soft-deleted nor purged.
	ListKeepVersions(ctx context.Context) ([]Artifact, error)

	// Purge calls fn, when not nil, on the current row and, when it returns
	// nil, deletes every version and file row, clears the published pointer
	// and sets purged_at, in one transaction; the row stays as a tombstone.
	// An error from fn writes nothing and is returned as is.
	Purge(ctx context.Context, slug string, at time.Time, fn func(a *Artifact) error) error

	// DeleteTombstone removes the row, freeing the slug.
	DeleteTombstone(ctx context.Context, slug string) error

	// OwnerUsage returns, for every user who owns an artifact that is not a
	// tombstone, how many they own and their usage as Usage counts it,
	// ordered by handle.
	OwnerUsage(ctx context.Context) ([]OwnerUsage, error)

	// CountArtifacts counts every artifact, tombstones included, by Status
	// and visibility.
	CountArtifacts(ctx context.Context) ([]StatusCount, error)

	// VersionTotals counts every version and sums their logical sizes.
	VersionTotals(ctx context.Context) (Totals, error)
}

// BlobIndex records the blobs the store holds and which of them a version
// still uses, for the garbage collector. Checked by storetest.RunBlobIndex.
type BlobIndex interface {
	// RecordBlobs upserts the blobs in one transaction, refreshing
	// created_at so a re-put blob survives the garbage collector's grace
	// window.
	RecordBlobs(ctx context.Context, blobs []StoredBlob, at time.Time) error

	// UnreferencedBlobs returns up to limit hashes that no file references
	// and whose created_at is before the given time.
	UnreferencedBlobs(ctx context.Context, before time.Time, limit int) ([]string, error)

	// BlobReferenced reports whether any version's file uses the blob.
	BlobReferenced(ctx context.Context, hash string) (bool, error)

	// KnownBlobs returns which of the hashes have a row, referenced or not,
	// in one query.
	KnownBlobs(ctx context.Context, hashes []string) (map[string]bool, error)

	DeleteBlob(ctx context.Context, hash string) error

	// DeleteBlobs deletes, in one transaction, the rows of those hashes
	// that no version references and whose created_at is still before the
	// given time, and returns how many.
	DeleteBlobs(ctx context.Context, hashes []string, before time.Time) (int, error)

	// BlobTotals counts the stored blobs and sums their sizes.
	BlobTotals(ctx context.Context) (Totals, error)
}

// LinkStore keeps share links, checked by storetest.RunLinks. Each method
// owns its transaction.
type LinkStore interface {
	// CreateShareLink adds l to the artifact; hash is the hex SHA-256 of
	// the link's token. ErrNotFound for an unknown slug. A link belongs to
	// the artifact row, not the slug: it goes when the tombstone does and
	// never opens a later artifact with the same slug.
	// passwordHash is the hash of the link's password, "" for a link that
	// opens without one. l.MayComment and l.Version are kept as given.
	CreateShareLink(ctx context.Context, slug string, l *ShareLink, hash, passwordHash string) error

	// ListShareLinks returns the artifact's links, revoked and expired
	// ones included, newest first.
	ListShareLinks(ctx context.Context, slug string) ([]ShareLink, error)

	// RevokeShareLink sets the revoke time of the artifact's link with
	// prefix, keeping an earlier one. ErrLinkNotFound when the artifact
	// has no such link.
	RevokeShareLink(ctx context.Context, slug, prefix string, at time.Time) error

	// RevokeUserShareLinks sets the revoke time of every unrevoked link
	// created by handle, on any artifact, and returns those links.
	RevokeUserShareLinks(ctx context.Context, handle string, at time.Time) ([]RevokedShareLink, error)

	// ShareLink returns the artifact's link whose token hashes to hash, in
	// any state, and its password hash ("" for none). ErrLinkNotFound
	// otherwise, including for another artifact's link.
	ShareLink(ctx context.Context, slug, hash string) (*ShareLink, string, error)

	// UseShareLink counts one opening of the artifact's link with prefix
	// and sets its last use to at. ErrLinkNotFound.
	UseShareLink(ctx context.Context, slug, prefix string, at time.Time) error
}

// Statuses of an artifact, one each, in the order the lifecycle checks them:
// a soft-deleted artifact that was stale counts as deleted.
const (
	StatusPurged      = "purged"
	StatusDeleted     = "deleted"
	StatusUnpublished = "unpublished"
	StatusStale       = "stale"
	StatusPublished   = "published"
)

// Statuses are every Status value.
var Statuses = []string{StatusPurged, StatusDeleted, StatusUnpublished, StatusStale, StatusPublished}

// StatusCount is how many artifacts have a status and visibility.
type StatusCount struct {
	Status     string
	Visibility Visibility
	Count      int64
}

// OwnerUsage is what one user owns: the artifacts that are not tombstones,
// and the bytes charged to their quota.
type OwnerUsage struct {
	Handle    string
	Artifacts int64
	Bytes     int64
}

// StoredBlob is a blob in the blob store, as RecordBlobs records it.
type StoredBlob struct {
	Hash string
	Size int64
}

// Totals is a count and a size in bytes.
type Totals struct {
	Count int64
	Bytes int64
}
