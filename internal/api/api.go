// Package api holds the wire types shared by the REST API, the MCP server and
// the CLI, and the error codes of internal/errcode under their wire names.
// It has no logic.
package api

import (
	"time"

	"github.com/PeterBooker/kazari/internal/errcode"
)

// VersionHeader names the version a bundle download holds, which a request
// for the published version does not know in advance.
const VersionHeader = "Kazari-Version"

const (
	CodeNotFound           = errcode.NotFound
	CodeVersionNotFound    = errcode.VersionNotFound
	CodeFileNotFound       = errcode.FileNotFound
	CodeUploadNotFound     = errcode.UploadNotFound
	CodeSlugTaken          = errcode.SlugTaken
	CodeVersionConflict    = errcode.VersionConflict
	CodePublishedNotLatest = errcode.PublishedNotLatest
	CodeTooLarge           = errcode.TooLarge
	CodeTooManyFiles       = errcode.TooManyFiles
	CodeTooManyUploads     = errcode.TooManyUploads
	CodeQuotaExceeded      = errcode.QuotaExceeded
	CodeInvalidSlug        = errcode.InvalidSlug
	CodeInvalidPath        = errcode.InvalidPath
	CodeInvalidMetadata    = errcode.InvalidMetadata
	CodeInvalidArgument    = errcode.InvalidArgument
	CodeForbidden          = errcode.Forbidden
	CodeUnauthorized       = errcode.Unauthorized
	CodeGone               = errcode.Gone
	CodeOffsetMismatch     = errcode.OffsetMismatch
	CodeDigestMismatch     = errcode.DigestMismatch
	CodeRateLimited        = errcode.RateLimited
	CodeHandleTaken        = errcode.HandleTaken
	CodeEmailTaken         = errcode.EmailTaken
	CodeInternal           = errcode.Internal
	CodeMethodNotAllowed   = errcode.MethodNotAllowed
	CodeEditNotFound       = errcode.EditNotFound
	CodeEditAmbiguous      = errcode.EditAmbiguous
	CodeAnchorMismatch     = errcode.AnchorMismatch
	CodeLinkNotFound       = errcode.LinkNotFound
	CodeFetchFailed        = errcode.FetchFailed
	CodeJobRunning         = errcode.JobRunning
	CodeLastAdmin          = errcode.LastAdmin
	CodeTooManyKeys        = errcode.TooManyKeys
	CodeSetupDone          = errcode.SetupDone
	CodeBackupRunning      = errcode.BackupRunning
	CodeNoSpace            = errcode.NoSpace
	CodeBusy               = errcode.Busy
	CodeThreadNotFound     = errcode.ThreadNotFound
	CodeThreadClaimed      = errcode.ThreadClaimed
	CodeCommentLimit       = errcode.CommentLimit
	CodeReviewDisabled     = errcode.ReviewDisabled
)

// ErrorCodes is every code above, the bounded set metrics count errors by.
var ErrorCodes = errcode.Codes

// Error is the body of every error response.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Current is set on upload_offset_mismatch: the staged size to resume from.
	Current *int64 `json:"current,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// ErrorResponse wraps Error as {"error": {...}}.
type ErrorResponse struct {
	Error Error `json:"error"`
}

// Artifact is the public record.
type Artifact struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Owner       string            `json:"owner"`
	Visibility  string            `json:"visibility"`
	Metadata    map[string]string `json:"metadata"`
	URL         string            `json:"url"`
	// ReviewURL is where the published version is commented on; empty on
	// OpenThreads counts the artifact's open comment threads; left out
	// when it has none, and for a credential without artifacts:review.
	OpenThreads int `json:"open_threads,omitempty"`
	// an instance without comments and for a slug too long to have one.
	ReviewURL        string     `json:"review_url,omitempty"`
	PublishedVersion int        `json:"published_version"`
	LatestVersion    int        `json:"latest_version"`
	SizeBytes        int64      `json:"size_bytes"`
	StaleAt          *time.Time `json:"stale_at,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	UnpublishedAt    *time.Time `json:"unpublished_at,omitempty"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
	PurgedAt         *time.Time `json:"purged_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Version is one immutable snapshot. Staged means it was added without
// being published and has not been published since.
type Version struct {
	Number    int       `json:"number"`
	Label     string    `json:"label,omitempty"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	SizeBytes int64     `json:"size_bytes"`
	Staged    bool      `json:"staged,omitempty"`
	URL       string    `json:"url"`
	Files     []File    `json:"files,omitempty"`
}

// File is one entry of a version.
type File struct {
	Path        string `json:"path"`
	Hash        string `json:"hash"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
}

// ArtifactDetail is GET /artifacts/{slug}.
type ArtifactDetail struct {
	Artifact Artifact  `json:"artifact"`
	Versions []Version `json:"versions"`
	// NextFilesBefore, with file lists, is the files_before of the next page
	// of them: versions below it have no Files yet. Absent on the last page.
	NextFilesBefore int `json:"next_files_before,omitempty"`
}

// PublishResult is returned by create, update and publish. VersionURL pins
// Version. Unchanged means the files matched the latest version and no
// version was added; Staged that Version is not published, so URL still
// serves Artifact.PublishedVersion; Warnings say what will stop the version
// rendering as published.
type PublishResult struct {
	URL        string `json:"url"`
	Version    int    `json:"version"`
	VersionURL string `json:"version_url"`
	// ReviewURL is where the page is commented on: the review address of
	// the published version, or of Version while it is staged.
	ReviewURL string   `json:"review_url,omitempty"`
	Unchanged bool     `json:"unchanged,omitempty"`
	Staged    bool     `json:"staged,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
	// Comments says what Version did to the artifact's open comment
	// threads; left out when it has none, and for a credential without
	// artifacts:review.
	Comments *CommentReport `json:"comments,omitempty"`
	Artifact Artifact       `json:"artifact"`
	Import   *ImportReport  `json:"import,omitempty"`
}

// CommentReport counts an artifact's open comment threads and names, by
// number, those whose words a version left changed (Moved), no longer holds
// (Gone) or cannot be judged on, since a script writes them (Unknown).
type CommentReport struct {
	Open    int   `json:"open"`
	Moved   []int `json:"moved,omitempty"`
	Gone    []int `json:"gone,omitempty"`
	Unknown []int `json:"unknown,omitempty"`
}

// ImportReport says what an import fetched, left out and found.
type ImportReport struct {
	Source         string         `json:"source"`
	Fetched        int            `json:"fetched"`
	Skipped        []SkippedFetch `json:"skipped"`
	ScriptsRemoved int            `json:"scripts_removed"`
	Notes          []string       `json:"notes"`
	Outline        []Landmark     `json:"outline"`
}

// SkippedFetch is a resource an import left remote, with the reason.
type SkippedFetch struct {
	URL    string `json:"url"`
	Reason string `json:"reason"`
}

// Landmark is a section of an imported page: the line its opening tag is
// on, that tag as text, and the first heading inside it.
type Landmark struct {
	Line    int    `json:"line"`
	Tag     string `json:"tag"`
	Heading string `json:"heading,omitempty"`
}

// ArtifactList is one page of GET /artifacts.
type ArtifactList struct {
	Items      []Artifact `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// FileInput is an inline file in a JSON create or update body.
type FileInput struct {
	Path        string `json:"path"`
	Content     string `json:"content,omitempty"`
	Encoding    string `json:"encoding,omitempty"` // "utf8" (default) | "base64"
	ContentType string `json:"content_type,omitempty"`
	// URL names content the server downloads instead of Content.
	URL    string `json:"url,omitempty"`
	Delete bool   `json:"delete,omitempty"`
}

// CreateArtifactRequest is the body of POST /artifacts and of create_artifact.
type CreateArtifactRequest struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Visibility  string            `json:"visibility,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Label       string            `json:"label,omitempty"`
	Files       []FileInput       `json:"files,omitempty"`
	UploadID    string            `json:"upload_id,omitempty"`
	// SourceURL imports a web page as the artifact; Files are added to it.
	SourceURL   string `json:"source_url,omitempty"`
	KeepScripts bool   `json:"keep_scripts,omitempty"`
}

// UpdateArtifactRequest is the JSON body of PUT /artifacts/{slug}, the
// manifest part of a multipart update, and the input of update_artifact.
type UpdateArtifactRequest struct {
	Name            *string            `json:"name,omitempty"`
	Description     *string            `json:"description,omitempty"`
	Metadata        map[string]*string `json:"metadata,omitempty"` // null deletes
	Visibility      *string            `json:"visibility,omitempty"`
	Label           string             `json:"label,omitempty"`
	ExpectedVersion int                `json:"expected_version,omitempty"`
	BaseVersion     int                `json:"base_version,omitempty"`
	KeepStale       bool               `json:"keep_stale,omitempty"`
	Restore         bool               `json:"restore,omitempty"`
	// Stage adds the version without publishing it.
	Stage    bool        `json:"stage,omitempty"`
	Files    []FileInput `json:"files,omitempty"`
	UploadID string      `json:"upload_id,omitempty"`
	// Mirror deletes the base version's files that the request does not
	// carry, so the new version holds exactly what was sent. REST only.
	Mirror bool `json:"mirror,omitempty"`
	// Resolves are the numbers of the comment threads the new version
	// answers: they are resolved in it.
	Resolves []int `json:"resolves,omitempty"`
}

// EditRequest is the JSON body of POST /artifacts/{slug}/edit: edits to one
// text file of the latest version, published as a new version unless Stage.
type EditRequest struct {
	Path            string `json:"path"`
	Edits           []Edit `json:"edits"`
	Label           string `json:"label,omitempty"`
	ExpectedVersion int    `json:"expected_version,omitempty"`
	BaseVersion     int    `json:"base_version,omitempty"`
	KeepStale       bool   `json:"keep_stale,omitempty"`
	Stage           bool   `json:"stage,omitempty"`
	// Resolves are the numbers of the comment threads the edit answers.
	Resolves []int `json:"resolves,omitempty"`
}

// Edit replaces old_text, or the lines from anchor start to end, with
// new_text, or inserts new_text as lines after or before an anchored line.
type Edit struct {
	OldText    string `json:"old_text,omitempty"`
	NewText    string `json:"new_text"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
	Start      string `json:"start,omitempty"`
	End        string `json:"end,omitempty"`
	After      string `json:"after,omitempty"`
	Before     string `json:"before,omitempty"`
}

// EditResult is the response of an edit.
type EditResult struct {
	URL        string         `json:"url"`
	Version    int            `json:"version"`
	VersionURL string         `json:"version_url"`
	ReviewURL  string         `json:"review_url,omitempty"`
	Staged     bool           `json:"staged,omitempty"`
	Path       string         `json:"path"`
	Edits      []EditOutcome  `json:"edits"`
	Warnings   []string       `json:"warnings,omitempty"`
	Comments   *CommentReport `json:"comments,omitempty"`
	Artifact   Artifact       `json:"artifact"`
}

// EditOutcome reports one edit: Match is exact, trailing_whitespace, indentation
// or anchor; StartLine and EndLine are where the new text sits in the new version.
// ExcerptOf names the edit whose excerpt also shows this one's lines.
type EditOutcome struct {
	Match        string `json:"match"`
	Replacements int    `json:"replacements"`
	StartLine    int    `json:"start_line"`
	EndLine      int    `json:"end_line"`
	Excerpt      string `json:"excerpt"`
	ExcerptOf    int    `json:"excerpt_of,omitempty"`
}

// CreateManifest is the manifest part of a multipart create.
type CreateManifest struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Visibility  string            `json:"visibility,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Label       string            `json:"label,omitempty"`
}

// PublishRequest moves the published pointer.
type PublishRequest struct {
	Version int `json:"version"`
	// Resolves are the numbers of the comment threads the version answers.
	Resolves []int `json:"resolves,omitempty"`
}

// StaleRequest marks an artifact stale; Grace is a Go duration string.
type StaleRequest struct {
	Grace string `json:"grace,omitempty"`
}

// StaleResult is the response of mark_stale.
type StaleResult struct {
	StaleAt   time.Time `json:"stale_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Artifact  Artifact  `json:"artifact"`
}

// PruneRequest is the body of POST /artifacts/{slug}/versions/prune: keep
// the Keep newest versions, the published one and the staged ones newer
// than it, and delete the rest.
type PruneRequest struct {
	Keep   int  `json:"keep"`
	DryRun bool `json:"dry_run,omitempty"`
}

// DeletedVersions answers a version deletion or a prune: the numbers
// deleted, oldest first, or with DryRun the ones a prune would delete.
type DeletedVersions struct {
	Deleted  []int    `json:"deleted"`
	DryRun   bool     `json:"dry_run,omitempty"`
	Artifact Artifact `json:"artifact"`
}

// VisibilityRequest sets visibility (public, unlisted, members, unpublished).
type VisibilityRequest struct {
	Visibility string `json:"visibility"`
}

// ShareLink is a share link of a members artifact, without its token.
// Prefix names it for revoking.
type ShareLink struct {
	Prefix     string     `json:"prefix"`
	Label      string     `json:"label,omitempty"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	Uses       int        `json:"uses"`
	Active     bool       `json:"active"`
	// Password is true for a link that asks for a password before it opens.
	Password bool `json:"password,omitempty"`
	// Comment is true for a link whose holder may comment: it opens the
	// review address. Version is the version the link names, which it
	// opens staged too.
	Comment bool `json:"comment,omitempty"`
	Version int  `json:"version,omitempty"`
}

// ShareLinkRequest is POST /artifacts/{slug}/share-links. ExpiresIn is a
// duration such as 72h or 7d; empty means 7 days. Password, when set, must
// be given before the link opens the page. Comment lets the link's holder
// comment, and Version names a version the link opens even while staged.
type ShareLinkRequest struct {
	Label     string `json:"label,omitempty"`
	ExpiresIn string `json:"expires_in,omitempty"`
	Password  string `json:"password,omitempty"`
	Comment   bool   `json:"comment,omitempty"`
	Version   int    `json:"version,omitempty"`
}

// CreatedShareLink carries the link's URL, which holds its token, exactly
// once.
type CreatedShareLink struct {
	URL       string    `json:"url"`
	ShareLink ShareLink `json:"share_link"`
	Artifact  Artifact  `json:"artifact"`
}

// ShareLinkList is GET /artifacts/{slug}/share-links, newest first.
type ShareLinkList struct {
	Items []ShareLink `json:"items"`
}

// OK is an empty success body.
type OK struct {
	OK bool `json:"ok"`
}

// BeginUploadRequest is the optional body of POST /uploads. Both fields
// together ask for an archive URL; the response then carries archive_url.
type BeginUploadRequest struct {
	ArchiveSHA256 string `json:"archive_sha256,omitempty"`
	ArchiveBytes  int64  `json:"archive_bytes,omitempty"`
	// ArchivePath sends one file instead of an archive, staged at this path.
	ArchivePath string `json:"archive_path,omitempty"`
}

// Upload describes an upload. ArchiveURL is set when the upload was begun
// with a digest: a PUT of the archive to it needs no credential.
type Upload struct {
	UploadID      string    `json:"upload_id"`
	ExpiresAt     time.Time `json:"expires_at"`
	MaxChunkBytes int64     `json:"max_chunk_bytes"`
	MaxTotalBytes int64     `json:"max_total_bytes"`
	ArchiveURL    string    `json:"archive_url,omitempty"`
}

// ArchiveResult acknowledges an archive received at an upload's archive URL.
type ArchiveResult struct {
	UploadID string `json:"upload_id"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
}

// ChunkResult acknowledges one chunk.
type ChunkResult struct {
	Path          string `json:"path"`
	BytesReceived int64  `json:"bytes_received"`
}

// Me is GET /me. Slugs is the credential's restriction: the slug patterns it
// may see and change, absent when it has none. ExpiresAt is when the
// credential ends whatever is done with it: an API key's expiry, or that of
// the key an OAuth connection was approved with.
type Me struct {
	Handle     string     `json:"handle"`
	Admin      bool       `json:"admin"`
	Role       string     `json:"role,omitempty"`
	Scopes     []string   `json:"scopes"`
	Source     string     `json:"source"`
	Slugs      []string   `json:"slugs,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	QuotaBytes int64      `json:"quota_bytes"`
	UsedBytes  int64      `json:"used_bytes"`
}

// User is an instance member.
type User struct {
	Handle      string     `json:"handle"`
	Email       string     `json:"email,omitempty"`
	DisplayName string     `json:"display_name,omitempty"`
	Role        string     `json:"role"`
	QuotaBytes  int64      `json:"quota_bytes"`
	UsedBytes   int64      `json:"used_bytes,omitempty"`
	DisabledAt  *time.Time `json:"disabled_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	// IdentityRefusedAt is when the identity check found that the identity
	// provider no longer vouches for the person, absent once they have
	// signed in there again, and while the check is off.
	IdentityRefusedAt *time.Time `json:"identity_refused_at,omitempty"`
	Identities        []Identity `json:"identities,omitempty"`
	// How the person signs in, on the admin API: whether they have set a
	// password, whether an invite is waiting for them to, their unused
	// recovery codes, their passkeys, their live keys and the latest of their sign-ins and
	// key uses.
	Password      bool       `json:"password,omitempty"`
	Invited       bool       `json:"invited,omitempty"`
	RecoveryCodes int        `json:"recovery_codes,omitempty"`
	Passkeys      int        `json:"passkeys,omitempty"`
	Keys          int        `json:"keys,omitempty"`
	LastActiveAt  *time.Time `json:"last_active_at,omitempty"`
	// Sessions counts the person's browser sessions, on GET /users/{handle}.
	Sessions *int `json:"sessions,omitempty"`
}

// Identity is an upstream identity linked to a user.
type Identity struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	Email   string `json:"email,omitempty"`
	// LastLoginAt is absent for an identity an admin linked that has not
	// signed in yet.
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
}

// CreateUserRequest is POST /users on the admin API.
type CreateUserRequest struct {
	Handle      string `json:"handle"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Role        string `json:"role,omitempty"` // member (default) | admin
	QuotaBytes  *int64 `json:"quota_bytes,omitempty"`
}

// InviteRequest is POST /invites on the admin API: a new user, and the
// link that lets them set a password.
type InviteRequest struct {
	Handle      string `json:"handle"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Role        string `json:"role,omitempty"` // member (default) | admin
	QuotaBytes  *int64 `json:"quota_bytes,omitempty"`
}

// LinkRequest is POST /users/{handle}/links: a new invite or reset link for
// an existing user, ending the one before it.
type LinkRequest struct {
	Purpose string `json:"purpose"` // invite | reset
	// RevokeAll makes using a reset link also revoke the user's API keys and
	// OAuth grants.
	RevokeAll bool `json:"revoke_all,omitempty"`
}

// Link is a single-use link that sets a password. User is empty for the
// setup link, which creates the first admin.
type Link struct {
	ID        int64     `json:"id"`
	User      string    `json:"user,omitempty"`
	Purpose   string    `json:"purpose"` // invite | reset | setup
	RevokeAll bool      `json:"revoke_all,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// CreatedLink is a new link with its address, which holds the token and is
// never available again.
type CreatedLink struct {
	Link
	URL string `json:"url"`
}

// Invited is the result of POST /invites.
type Invited struct {
	User User        `json:"user"`
	Link CreatedLink `json:"link"`
}

// Ready is GET /ready on the admin API: the checks of a running server.
type Ready struct {
	Ready     bool      `json:"ready"` // no check failed
	CheckedAt time.Time `json:"checked_at"`
	Checks    []Check   `json:"checks"`
	// Update is absent until the update check has got an answer, and on an
	// instance that does not run it.
	Update *Update `json:"update,omitempty"`
}

// Update is the last answer of the daily update check.
type Update struct {
	Latest    string    `json:"latest"`
	Newer     bool      `json:"newer"` // than the running version
	CheckedAt time.Time `json:"checked_at"`
}

// Check is one readiness finding. Detail ends with what to do next when
// Status is warn or fail.
type Check struct {
	Check  string `json:"check"`
	Status string `json:"status"` // ok | warn | fail | skip
	Detail string `json:"detail"`
}

// UpdateUserRequest is PATCH /users/{handle}.
type UpdateUserRequest struct {
	Email       *string `json:"email,omitempty"`
	DisplayName *string `json:"display_name,omitempty"`
	Role        *string `json:"role,omitempty"`
	QuotaBytes  *int64  `json:"quota_bytes,omitempty"`
	Disabled    *bool   `json:"disabled,omitempty"`
}

// LinkIdentityRequest is POST /users/{handle}/identities.
type LinkIdentityRequest struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	Email   string `json:"email,omitempty"`
}

// APIKey is a key as listed (never the secret). Slugs is its restriction,
// absent when it has none; IssuedBy the prefix of the key it was issued
// with, absent when an admin issued it.
type APIKey struct {
	Prefix     string     `json:"prefix"`
	Label      string     `json:"label,omitempty"`
	Scopes     []string   `json:"scopes"`
	Slugs      []string   `json:"slugs,omitempty"`
	IssuedBy   string     `json:"issued_by,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// IssueKeyRequest is POST /users/{handle}/keys and POST /me/keys. Slugs are
// slug patterns, an exact slug or a prefix ending in "*"; ExpiresIn is a
// duration such as 720h or 90d.
type IssueKeyRequest struct {
	Label     string   `json:"label,omitempty"`
	Scopes    []string `json:"scopes,omitempty"` // default: read, write, share, delete
	Slugs     []string `json:"slugs,omitempty"`
	ExpiresIn string   `json:"expires_in,omitempty"`
}

// IssuedKey carries the secret exactly once. Replaces is set by a rotation:
// the key the new one replaces, with the expiry the rotation gave it.
type IssuedKey struct {
	Key      string  `json:"key"`
	APIKey   APIKey  `json:"api_key"`
	Replaces *APIKey `json:"replaces,omitempty"`
}

// Publisher is a repository whose CI jobs get keys in exchange for the OIDC
// token their CI issues them. TTL is how long such a key lasts, as a duration.
type Publisher struct {
	ID           int64      `json:"id"`
	Issuer       string     `json:"issuer"`
	Repository   string     `json:"repository"`
	RepositoryID string     `json:"repository_id,omitempty"`
	Handle       string     `json:"handle"`
	Slugs        []string   `json:"slugs"`
	Scopes       []string   `json:"scopes"`
	TTL          string     `json:"ttl"`
	CreatedBy    string     `json:"created_by,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
}

// AddPublisherRequest is POST /publishers on the admin API. Issuer is
// "github", "gitlab" or an https address; TTL a duration such as 30m.
type AddPublisherRequest struct {
	Issuer     string   `json:"issuer"`
	Repository string   `json:"repository"`
	Handle     string   `json:"handle"`
	Slugs      []string `json:"slugs"`
	Scopes     []string `json:"scopes,omitempty"` // default: read, write
	TTL        string   `json:"ttl,omitempty"`    // default: 1h
}

// CIKeyRequest is POST /ci/key: the OIDC token a CI issued the job, with the
// API's address as its audience.
type CIKeyRequest struct {
	Token string `json:"token"`
}

// RotateKeyRequest is the optional body of the two rotate routes. Overlap is
// how long the old key keeps working, such as 24h (the default), 7d (the
// most) or 0.
type RotateKeyRequest struct {
	Overlap string `json:"overlap,omitempty"`
}

// TransferRequest is POST /artifacts/{slug}/transfer.
type TransferRequest struct {
	Owner string `json:"owner"`
}

// TransferredArtifacts answers POST /users/{handle}/transfer: the slugs that
// changed owner.
type TransferredArtifacts struct {
	Transferred []string `json:"transferred"`
}

// JobStatus is one scheduler job.
type JobStatus struct {
	Name      string     `json:"name"`
	Every     string     `json:"every"`
	LastRun   *time.Time `json:"last_run,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	NextRun   *time.Time `json:"next_run,omitempty"`
	Running   bool       `json:"running"`
}

// ViewTotals are page views over a range of days. Visitors is the sum of
// each day's visitors: one person on three days counts three times.
type ViewTotals struct {
	Views       int64 `json:"views"`
	Visitors    int64 `json:"visitors"`
	MemberViews int64 `json:"member_views"`
	LinkViews   int64 `json:"link_views"`
}

// ViewDay is one UTC day's views; Day is YYYY-MM-DD.
type ViewDay struct {
	Day string `json:"day"`
	ViewTotals
}

// ArtifactViewTotals are one artifact's views over a range.
type ArtifactViewTotals struct {
	Slug string `json:"slug"`
	ViewTotals
}

// ViewSummary is GET /views: the instance's views from From to To, both
// YYYY-MM-DD and included, a day each in Days, the most viewed artifacts in
// Top.
type ViewSummary struct {
	From   string               `json:"from"`
	To     string               `json:"to"`
	Days   []ViewDay            `json:"days"`
	Totals ViewTotals           `json:"totals"`
	Top    []ArtifactViewTotals `json:"top"`
}

// ViewFile is the views of one file of an artifact.
type ViewFile struct {
	Path  string `json:"path"`
	Views int64  `json:"views"`
}

// ViewReader is a member who opened a members page.
type ViewReader struct {
	Handle  string    `json:"handle"`
	Name    string    `json:"name,omitempty"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	Views   int64     `json:"views"`
}

// ArtifactViews is GET /artifacts/{slug}/views. Readers are the latest
// first and not bound to the range.
type ArtifactViews struct {
	Slug    string       `json:"slug"`
	From    string       `json:"from"`
	To      string       `json:"to"`
	Days    []ViewDay    `json:"days"`
	Totals  ViewTotals   `json:"totals"`
	Files   []ViewFile   `json:"files"`
	Readers []ViewReader `json:"readers"`
}

// AuditList is one page of GET /audit, newest first.
type AuditList struct {
	Events     []AuditEvent `json:"events"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

// AuditEvent is one audit row.
type AuditEvent struct {
	At      time.Time         `json:"at"`
	Actor   string            `json:"actor"`
	Action  string            `json:"action"`
	Slug    string            `json:"slug,omitempty"`
	Subject string            `json:"subject,omitempty"`
	Details map[string]string `json:"details,omitempty"`
}

// OAuthGrant is a client's connection for a user. ID is the number in the
// "oauth:<id>" credential of the audit log and stays the same across
// refreshes. CreatedAt is the last refresh, ExpiresAt when the grant lapses
// unless it is refreshed again, and KeyPrefix the API key it was approved
// with, whose scopes, restriction and expiry it shares.
type OAuthGrant struct {
	ID        int64      `json:"id"`
	ClientID  string     `json:"client_id"`
	Client    string     `json:"client,omitempty"`
	User      string     `json:"user"`
	Scopes    []string   `json:"scopes"`
	KeyPrefix string     `json:"key_prefix,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// Health is GET /health.
type Health struct {
	Status  string `json:"status"`
	Version string `json:"version,omitempty"` // admin host only
}

// Thread is a run of comments about one spot of one file of an artifact.
// Number names it within its artifact.
type Thread struct {
	Slug   string `json:"slug"`
	Number int    `json:"number"`
	// Status is open or resolved.
	Status string `json:"status"`
	// Version and Path are where the thread was written: the version shown
	// and the file behind the page.
	Version int    `json:"version"`
	Path    string `json:"path"`
	Anchor  Anchor `json:"anchor"`
	// Placement is where the newest version left the anchor.
	Placement *Placement `json:"placement,omitempty"`
	// Comments are oldest first: every one, or in a listing the first.
	// CommentCount counts those a person can read.
	Comments     []Comment  `json:"comments"`
	CommentCount int        `json:"comment_count"`
	CreatedAt    time.Time  `json:"created_at"`
	ResolvedAt   *time.Time `json:"resolved_at,omitempty"`
	// ResolvedIn is the version that answered the thread.
	ResolvedIn int    `json:"resolved_in,omitempty"`
	Claim      *Claim `json:"claim,omitempty"`
}

// Anchor is what a thread points at. Kind is text (Quote is set), element,
// point (a spot of Element, as fractions of its box) or page.
type Anchor struct {
	Kind     string          `json:"kind"`
	Hash     string          `json:"hash,omitempty"`
	Quote    *AnchorQuote    `json:"quote,omitempty"`
	Element  *AnchorElement  `json:"element,omitempty"`
	Point    *AnchorPoint    `json:"point,omitempty"`
	Viewport *AnchorViewport `json:"viewport,omitempty"`
}

// AnchorQuote is words of the page with the text either side of them.
type AnchorQuote struct {
	Exact  string `json:"exact"`
	Prefix string `json:"prefix,omitempty"`
	Suffix string `json:"suffix,omitempty"`
}

// AnchorElement names an element of the page.
type AnchorElement struct {
	Selector string `json:"selector,omitempty"`
	Tag      string `json:"tag"`
	ID       string `json:"id,omitempty"`
	Text     string `json:"text,omitempty"`
}

// AnchorPoint is a spot as fractions of its element's box.
type AnchorPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// AnchorViewport is the reader's window when they wrote, in CSS pixels.
type AnchorViewport struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	DPR    float64 `json:"dpr,omitempty"`
}

// Placement is where a version left a thread's anchor. State is bound (as
// written), moved (similar text, in Quote), gone or unknown (the stored
// file never held it, so only a browser can say).
type Placement struct {
	Version int          `json:"version"`
	State   string       `json:"state"`
	Quote   *AnchorQuote `json:"quote,omitempty"`
}

// Comment is one row of a thread. Kind is comment, resolve or reopen; the
// last two have no body.
type Comment struct {
	ID        int64         `json:"id"`
	Kind      string        `json:"kind"`
	Author    CommentAuthor `json:"author"`
	Body      string        `json:"body,omitempty"`
	CreatedAt time.Time     `json:"created_at"`
	EditedAt  *time.Time    `json:"edited_at,omitempty"`
	Deleted   bool          `json:"deleted,omitempty"`
}

// CommentAuthor is who wrote a comment. Kind is member, agent (written
// with the credential of the user Handle names) or guest (someone outside
// the instance, who typed Name on the share link that Link labels).
type CommentAuthor struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Handle     string `json:"handle,omitempty"`
	Link       string `json:"link,omitempty"`
	LinkPrefix string `json:"link_prefix,omitempty"`
}

// Claim is a credential working on a thread until a time. Mine is whether
// it is the credential of this request.
type Claim struct {
	By    string    `json:"by"`
	Until time.Time `json:"until"`
	Mine  bool      `json:"mine"`
}

// ThreadList is one page of threads. OpenThreads counts the artifact's open
// threads, whatever the filter; a listing across artifacts leaves it out.
type ThreadList struct {
	Items       []Thread `json:"items"`
	NextCursor  string   `json:"next_cursor,omitempty"`
	OpenThreads *int     `json:"open_threads,omitempty"`
}

// CommentRequest is POST /artifacts/{slug}/comments: a reply to Thread, or
// a new thread on Path, at Quote when it is set and on the whole file
// otherwise. Version is the version a new thread is about (0 for the
// published one), or the one a resolving reply names.
type CommentRequest struct {
	Thread  int    `json:"thread,omitempty"`
	Path    string `json:"path,omitempty"`
	Quote   string `json:"quote,omitempty"`
	Version int    `json:"version,omitempty"`
	Body    string `json:"body"`
	// Resolve also resolves the thread replied to.
	Resolve bool `json:"resolve,omitempty"`
	// Agent marks the comment as written by an agent with this credential,
	// not by its person.
	Agent          bool   `json:"agent,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// ResolveRequest is POST /artifacts/{slug}/comments/resolve: resolve the
// threads, or reopen them, or release the claims on them. Version is the
// version that answers them, 0 for the latest.
type ResolveRequest struct {
	Threads []int `json:"threads"`
	Reopen  bool  `json:"reopen,omitempty"`
	Release bool  `json:"release,omitempty"`
	Version int   `json:"version,omitempty"`
	Agent   bool  `json:"agent,omitempty"`
}

// ClaimRequest is POST /artifacts/{slug}/comments/claim.
type ClaimRequest struct {
	Threads []int `json:"threads"`
}
