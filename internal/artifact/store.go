package artifact

import (
	"context"
	"time"
)

// Store is the persistence contract, checked by storetest.Run. Each method
// owns its transaction; users are named by handle and callers pass the time.
type Store interface {
	// Create inserts a with its first version (setting v.ID, v.Number = 1 and
	// each empty UploadedBy to v.CreatedBy), the blob rows and the owner's
	// actor row. ErrSlugTaken also covers tombstones. ErrQuotaExceeded, with
	// nothing written, when quota > 0 and usage plus v's would exceed it.
	Create(ctx context.Context, a *Artifact, v *Version, quota int64) error

	// Get returns tombstones too, or ErrNotFound.
	Get(ctx context.Context, slug string) (*Artifact, error)

	// GetVersion returns the version with its Files. The message of
	// ErrVersionNotFound says when the version was deleted.
	GetVersion(ctx context.Context, slug string, number int) (*Version, error)

	// ListVersions returns newest first, without Files.
	ListVersions(ctx context.Context, slug string) ([]Version, error)

	// AddVersion calls fn on the current row and, when it returns nil, inserts
	// v (setting v.ID, v.Number = latest+1 and UploadedBy as Create does),
	// publishes it unless v.Staged, writes what fn may change (name,
	// description, visibility, metadata, lifecycle times, updated_at), records
	// the blobs and marks v.CreatedBy an updater. Nothing is written on an
	// error from fn (returned as is), on ErrVersionConflict when expected != 0
	// is not the latest number, or on a quota failure as for Create.
	AddVersion(ctx context.Context, slug string, v *Version, expected int, quota int64, fn func(a *Artifact) error) error

	// DeleteVersions calls fn on the current row and its versions (newest
	// first, without Files) and deletes the numbers fn returns, with their
	// file rows, returning them. Blobs stay for the garbage collector. The
	// published and latest version are never deleted (ErrInvalidArgument),
	// and a number without a version is ErrVersionNotFound; nothing is
	// written then, nor on an error from fn, which is returned as is.
	DeleteVersions(ctx context.Context, slug string, fn func(a *Artifact, vs []Version) ([]int, error)) ([]int, error)

	// Update calls fn on the current row and, when it returns nil, writes its
	// mutable fields (including OwnerHandle and PublishedVersion), clears
	// Staged on the published version and marks `by` an updater unless empty.
	// Fields fn leaves alone keep concurrent changes. An error from fn writes
	// nothing.
	Update(ctx context.Context, slug, by string, fn func(a *Artifact) error) error

	// TransferOwned gives every artifact of from, soft-deleted ones included
	// and tombstones not, to to, sets updated_at to at and marks `by` an
	// updater unless empty. It returns the slugs moved, sorted.
	// ErrInvalidArgument for an unknown handle, with nothing written.
	TransferOwned(ctx context.Context, from, to, by string, at time.Time) ([]string, error)

	// Involved reports whether the handle created or updated the artifact
	// (ListQuery.Mine); false for an unknown slug or handle.
	Involved(ctx context.Context, slug, handle string) (bool, error)

	// List never lists tombstones.
	List(ctx context.Context, q ListQuery) (ListPage, error)

	// ResolvePublished includes the lifecycle times (to choose between 404
	// and 410) and HeadersHash, and leaves LatestVersion 0. ErrNotFound only
	// when no row exists.
	ResolvePublished(ctx context.Context, slug string) (*Published, error)

	// ResolveVersion is ResolvePublished for one version, with LatestVersion
	// set; a number below the latest without a version has VersionDeleted
	// set. ErrVersionNotFound for any other missing number.
	ResolveVersion(ctx context.Context, slug string, number int) (*Published, error)

	Files(ctx context.Context, versionID int64) ([]File, error)

	// File matches path exactly, else ErrNotFound.
	File(ctx context.Context, versionID int64, path string) (*File, error)

	// FileOrigin returns the file's UploadedBy, or ErrNotFound.
	FileOrigin(ctx context.Context, versionID int64, path string) (*FileOrigin, error)

	// Usage sums every version of the handle's artifacts: size plus
	// FileChargeBytes per file.
	Usage(ctx context.Context, ownerHandle string) (int64, error)

	// The sweep's queries, oldest first; each excludes later states.
	ListExpired(ctx context.Context, now time.Time) ([]Artifact, error)          // expires_at <= now, not deleted
	ListRetentionDue(ctx context.Context, before time.Time) ([]Artifact, error)  // deleted_at <= before, not purged
	ListTombstonesDue(ctx context.Context, before time.Time) ([]Artifact, error) // purged_at <= before

	// ListKeepVersions returns live artifacts whose metadata sets MetaKeepVersions.
	ListKeepVersions(ctx context.Context) ([]Artifact, error)

	// Purge calls fn, when not nil, on the current row and, when it returns
	// nil, deletes every version and file row, clears the published pointer
	// and sets purged_at; the row stays as a tombstone. An error from fn
	// writes nothing and is returned as is.
	Purge(ctx context.Context, slug string, at time.Time, fn func(a *Artifact) error) error

	DeleteTombstone(ctx context.Context, slug string) error

	// OwnerUsage returns, per owner of a non-tombstone artifact, the count
	// and Usage, ordered by handle.
	OwnerUsage(ctx context.Context) ([]OwnerUsage, error)

	// CountArtifacts counts tombstones too.
	CountArtifacts(ctx context.Context) ([]StatusCount, error)

	VersionTotals(ctx context.Context) (Totals, error)
}

// BlobIndex records the blobs for the garbage collector, checked by
// storetest.RunBlobIndex.
type BlobIndex interface {
	// RecordBlobs refreshes created_at so a re-put blob survives the
	// garbage collector's grace window.
	RecordBlobs(ctx context.Context, blobs []StoredBlob, at time.Time) error

	// UnreferencedBlobs returns up to limit unreferenced hashes created before the given time.
	UnreferencedBlobs(ctx context.Context, before time.Time, limit int) ([]string, error)

	BlobReferenced(ctx context.Context, hash string) (bool, error)

	// KnownBlobs returns which hashes have a row, referenced or not.
	KnownBlobs(ctx context.Context, hashes []string) (map[string]bool, error)

	DeleteBlob(ctx context.Context, hash string) error

	// DeleteBlobs deletes the unreferenced rows among hashes created before
	// the given time, and returns how many.
	DeleteBlobs(ctx context.Context, hashes []string, before time.Time) (int, error)

	BlobTotals(ctx context.Context) (Totals, error)
}

// LinkStore keeps share links, checked by storetest.RunLinks.
type LinkStore interface {
	// CreateShareLink adds l; hash is the hex SHA-256 of the token and
	// passwordHash that of the password, "" for none. ErrNotFound for an
	// unknown slug. A link belongs to the artifact row, not the slug: it goes
	// with the tombstone and never opens a later artifact with the same slug.
	CreateShareLink(ctx context.Context, slug string, l *ShareLink, hash, passwordHash string) error

	// ListShareLinks returns revoked and expired links too, newest first.
	ListShareLinks(ctx context.Context, slug string) ([]ShareLink, error)

	// RevokeShareLink keeps an earlier revoke time. ErrLinkNotFound for an
	// unknown prefix.
	RevokeShareLink(ctx context.Context, slug, prefix string, at time.Time) error

	// RevokeUserShareLinks revokes every unrevoked link created by handle, on
	// any artifact, and returns them.
	RevokeUserShareLinks(ctx context.Context, handle string, at time.Time) ([]RevokedShareLink, error)

	// ShareLink returns the link in any state and its password hash.
	// ErrLinkNotFound otherwise, including for another artifact's link.
	ShareLink(ctx context.Context, slug, hash string) (*ShareLink, string, error)

	// UseShareLink counts one opening. ErrLinkNotFound.
	UseShareLink(ctx context.Context, slug, prefix string, at time.Time) error
}

// Statuses are in the order the lifecycle checks them: a soft-deleted stale
// artifact counts as deleted.
const (
	StatusPurged      = "purged"
	StatusDeleted     = "deleted"
	StatusUnpublished = "unpublished"
	StatusStale       = "stale"
	StatusPublished   = "published"
)

var Statuses = []string{StatusPurged, StatusDeleted, StatusUnpublished, StatusStale, StatusPublished}

type StatusCount struct {
	Status     string
	Visibility Visibility
	Count      int64
}

// OwnerUsage counts non-tombstone artifacts and the bytes charged to quota.
type OwnerUsage struct {
	Handle    string
	Artifacts int64
	Bytes     int64
}

type StoredBlob struct {
	Hash string
	Size int64
}

type Totals struct {
	Count int64
	Bytes int64
}
