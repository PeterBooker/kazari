// Package artifact is the artifact domain: types, validation, the Service
// that holds the rules, its queries (Store) and its wire types.
package artifact

import (
	"io"
	"time"

	"github.com/PeterBooker/kazari/internal/textedit"
)

// Visibility controls who may open an artifact and who sees it listed.
// Unlisted is left out of other people's listings; Members needs a sign-in
// or share link and is listed like Public; Private opens for the owner and
// admins alone, and no share link opens it.
type Visibility string

const (
	Public   Visibility = "public"
	Unlisted Visibility = "unlisted"
	Members  Visibility = "members"
	Private  Visibility = "private"
)

// Gated: a sign-in or a share link is needed to open it.
func (v Visibility) Gated() bool { return v == Members || v == Private }

// Unpublished is a SetVisibility value, never a stored Visibility.
const Unpublished = "unpublished"

// Metadata keys the server interprets; all others are opaque.
const (
	MetaSPA            = "kazari.spa"       // "true" serves index.html for any extension-less miss
	MetaIndexable      = "kazari.indexable" // "true" drops the X-Robots-Tag: noindex header
	MetaCSP            = "kazari.csp"       // adds sources to the instance Content-Security-Policy
	MetaFrameAncestors = "kazari.frame_ancestors"
	// MetaKeepVersions (1 to MaxKeepVersions) overrides Lifecycle.KeepVersions.
	MetaKeepVersions = "kazari.keep_versions"
	// MetaReviewTheme defaults to ReviewThemeDark.
	MetaReviewTheme = "kazari.review_theme"
)

const (
	ReviewThemeDark  = "dark"
	ReviewThemeLight = "light"
)

type Artifact struct {
	Slug        string
	Name        string
	Description string
	OwnerHandle string
	Visibility  Visibility
	Metadata    map[string]string
	Review      bool
	// Locked lets only the owner and admins change it, whatever the write policy.
	Locked bool

	// PublishedVersion is 0 when nothing is published (a purged artifact).
	PublishedVersion int
	LatestVersion    int
	// VersionCount is below LatestVersion once versions were deleted.
	VersionCount int
	SizeBytes    int64

	StaleAt       *time.Time
	ExpiresAt     *time.Time
	UnpublishedAt *time.Time
	DeletedAt     *time.Time
	PurgedAt      *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type Version struct {
	// ID is the store's row id, never exposed through an API.
	ID        int64
	Number    int
	Label     string
	CreatedBy string // handle
	CreatedAt time.Time
	SizeBytes int64
	// Staged is served only to signed-in members until published.
	Staged bool
	Files  []File // sorted by Path; empty unless requested

	// Unchanged, Warnings and Edited describe the publish that returned the
	// version and are never stored. Unchanged: the files matched the latest
	// version, which is returned instead of a new one, and nothing was
	// published.
	Unchanged bool
	Warnings  []string
	Edited    []FileEdits
}

type FileEdits struct {
	Path     string
	Outcomes []textedit.Outcome
}

type File struct {
	Path        string // normalised, no leading slash
	Hash        string // hex sha256
	Size        int64
	ContentType string
	// UploadedBy is whoever first put this content at this path, kept while
	// later versions carry it unchanged. The store fills it in when empty.
	UploadedBy string
}

// FileInput is a file added to or removed from a version. On update, Edits
// instead of Content edits the base version's text file at Path.
type FileInput struct {
	Path        string
	Content     io.Reader // nil with Delete=true removes the path on update
	ContentType string    // optional; derived from the extension, then sniffed
	Delete      bool
	Edits       []textedit.Edit
	// stored is Content once an attempt at the version has read and stored it.
	stored *File
}

type Actor struct {
	Handle     string
	Admin      bool
	QuotaBytes int64 // 0 means unlimited
	// Credential is "api_key:<prefix>", "oauth:<id>" or "admin_token", for
	// the audit trail; empty for System.
	Credential string
	// CanDelete is artifacts:delete, which MarkStale needs on others' artifacts.
	CanDelete bool
	// Slugs restricts the credential to these patterns (see MatchSlug); empty
	// means none. It only narrows.
	Slugs []string
	// Operator is the admin token or socket: Handle is only an audit name.
	Operator bool
}

var System = Actor{Handle: "scheduler", Admin: true}

type CreateRequest struct {
	Slug        string
	Name        string
	Description string
	Visibility  Visibility // defaults to Options.DefaultVisibility
	Metadata    map[string]string
	// Review needs Options.Review.
	Review bool
	Locked bool
	Label  string
	Files  []FileInput
}

// UpdateRequest changes fields and, unless Files is empty, adds a version.
// Nil pointers leave a field alone.
type UpdateRequest struct {
	Slug        string
	Name        *string
	Description *string
	Metadata    map[string]*string // nil value deletes the key
	// Review on needs Options.Review.
	Review *bool
	// Locked is set only by the owner or an admin.
	Locked *bool
	// Visibility is applied last, as SetVisibility does, so it takes
	// Unpublished and a restore comes first.
	Visibility      *Visibility
	Label           string
	ExpectedVersion int // compared with LatestVersion; 0 = no check
	// BaseVersion 0 is the latest, refused while an earlier version is published.
	BaseVersion int
	KeepStale   bool // a new version or a restore normally clears stale_at/expires_at
	Restore     bool
	// Stage needs Files.
	Stage bool
	Files []FileInput
}

// AccessOnly reports a change of who opens the artifact (Visibility) or who
// changes it (Locked) alone, which needs only the right to share.
func (r UpdateRequest) AccessOnly() bool {
	return (r.Visibility != nil || r.Locked != nil) && len(r.Files) == 0 && r.Name == nil && r.Description == nil &&
		len(r.Metadata) == 0 && r.Review == nil && !r.Restore && !r.Stage && r.ExpectedVersion == 0
}

// ListQuery filters a listing. Viewer sees public artifacts plus any it
// created or updated; All sees every artifact. Slugs overrides everything
// else when not empty.
type ListQuery struct {
	Viewer   string            // handle
	All      bool              // admin only
	Slugs    []string          // an actor's restriction, see MatchSlug
	Mine     string            // "", "created", "updated", "any" (relative to Viewer)
	Owner    string            // handle
	Metadata map[string]string // every pair must match
	Stale    string            // "", "include" (default), "exclude", "only"
	Deleted  string            // "", "exclude" (default), "include", "only"
	// Published keeps artifacts that are not unpublished, whatever their visibility.
	Published bool
	// Search matches slug or name ignoring ASCII case; at most MaxSearchLen bytes.
	Search string
	// Visibility is "", a Visibility (and not unpublished), or unpublished.
	Visibility string
	Cursor     string
	Limit      int // 0 = store default (50); capped at 200
}

const MaxSearchLen = 100

// Validate reports ErrInvalidArgument for a filter value outside its set.
func (q ListQuery) Validate() error {
	switch q.Mine {
	case "", "created", "updated", "any":
	default:
		return Errorf(ErrInvalidArgument, "mine must be created, updated or any")
	}
	switch q.Stale {
	case "", "include", "exclude", "only":
	default:
		return Errorf(ErrInvalidArgument, "stale must be include, exclude or only")
	}
	switch q.Deleted {
	case "", "exclude", "include", "only":
	default:
		return Errorf(ErrInvalidArgument, "deleted must be exclude, include or only")
	}
	switch Visibility(q.Visibility) {
	case "", Public, Unlisted, Members, Private, Unpublished:
	default:
		return Errorf(ErrInvalidArgument, "visibility must be public, unlisted, members, private or unpublished")
	}
	if len(q.Search) > MaxSearchLen {
		return Errorf(ErrInvalidArgument, "the search text is longer than %d bytes", MaxSearchLen)
	}
	return nil
}

type ListPage struct {
	Items      []Artifact
	NextCursor string // empty on the last page
}

type Published struct {
	ArtifactID    int64
	Slug          string
	VersionID     int64 // 0 when nothing is published
	VersionNumber int
	Staged        bool
	// VersionDeleted is set by ResolveVersion for a number below LatestVersion
	// whose version was deleted.
	LatestVersion  int
	VersionDeleted bool
	Visibility     Visibility
	// Owner is the owner's handle for a Private artifact, which only they and
	// admins open; empty otherwise, so a page view reads no handle.
	Owner         string
	Metadata      map[string]string
	UnpublishedAt *time.Time
	DeletedAt     *time.Time
	PurgedAt      *time.Time
	// HeadersHash is the hash of the version's headers.File, empty when none.
	HeadersHash string
	Review      bool

	// Derived from Metadata by Service; the store leaves them zero.
	SPA            bool
	Indexable      bool
	CSP            string // empty = instance default
	FrameAncestors string
}

func (p *Published) DeriveFlags() {
	p.SPA = p.Metadata[MetaSPA] == "true"
	p.Indexable = p.Metadata[MetaIndexable] == "true"
	p.CSP = p.Metadata[MetaCSP]
	p.FrameAncestors = p.Metadata[MetaFrameAncestors]
}

// Gated includes a staged version, which only a share link naming it opens.
func (p *Published) Gated() bool { return p.Visibility.Gated() || p.Staged }

func (p *Published) Servable() bool {
	return p.VersionID != 0 && p.UnpublishedAt == nil && p.DeletedAt == nil && p.PurgedAt == nil
}

// FileOrigin says who first put a file's content at its path. A handle with
// no user (the admin token, the scheduler) counts as an admin.
type FileOrigin struct {
	Author   string
	Admin    bool
	Disabled bool
	Owner    string // the artifact's owner now
	Locked   bool   // the artifact's lock now
}

// ShareLink opens one members-only artifact without signing in. Its token,
// kzs_<prefix>_<secret>, is shown once; the store keeps only its hash.
type ShareLink struct {
	Prefix      string
	Label       string
	CreatedBy   string // handle
	CreatedAt   time.Time
	ExpiresAt   time.Time
	RevokedAt   *time.Time
	LastUsedAt  *time.Time
	Uses        int // times the link was opened
	HasPassword bool
	// MayComment lets the holder comment, under a name they type, while
	// review is on.
	MayComment bool
	// Version is the version the link names, 0 for none. A link opens every
	// unstaged version, and the one it names even staged.
	Version int
}

func (l *ShareLink) Active(now time.Time) bool {
	return l.RevokedAt == nil && now.Before(l.ExpiresAt)
}

type RevokedShareLink struct {
	Slug   string
	Prefix string
}

type SweepReport struct {
	SoftDeleted     int // stale past expiry
	Purged          int // soft-deleted past retention
	Freed           int // tombstones removed
	VersionsDeleted int // past an artifact's MetaKeepVersions
}

// OrphanReport: Ran is false when the last sweep was too recent.
type OrphanReport struct {
	Ran     bool
	Removed int   // blob files no row recorded
	Bytes   int64 // their size
}
