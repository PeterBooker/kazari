// Package api holds the wire types shared by the REST API, the MCP server and
// the CLI. It has no logic.
package api

import (
	"time"
)

// VersionHeader names the version a bundle download holds, which a request
// for the published version does not know in advance.
const VersionHeader = "Kazari-Version"

type Artifact struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Owner       string            `json:"owner"`
	Visibility  string            `json:"visibility"`
	Metadata    map[string]string `json:"metadata"`
	URL         string            `json:"url"`
	Review      bool              `json:"review"`
	// OpenThreads is left out when there are none, and for a credential without artifacts:review.
	OpenThreads      int        `json:"open_threads,omitempty"`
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

type File struct {
	Path        string `json:"path"`
	Hash        string `json:"hash"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
}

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
	URL        string   `json:"url"`
	Version    int      `json:"version"`
	VersionURL string   `json:"version_url"`
	Unchanged  bool     `json:"unchanged,omitempty"`
	Staged     bool     `json:"staged,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	// Comments is left out when it has none, and for a credential without artifacts:review.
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

type ImportReport struct {
	Source         string         `json:"source"`
	Fetched        int            `json:"fetched"`
	Skipped        []SkippedFetch `json:"skipped"`
	ScriptsRemoved int            `json:"scripts_removed"`
	Notes          []string       `json:"notes"`
	Outline        []Landmark     `json:"outline"`
}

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

type ArtifactList struct {
	Items      []Artifact `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

type FileInput struct {
	Path        string `json:"path"`
	Content     string `json:"content,omitempty"`
	Encoding    string `json:"encoding,omitempty"` // "utf8" (default) | "base64"
	ContentType string `json:"content_type,omitempty"`
	// URL names content the server downloads instead of Content.
	URL    string `json:"url,omitempty"`
	Delete bool   `json:"delete,omitempty"`
}

type CreateArtifactRequest struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Visibility  string            `json:"visibility,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Review      bool              `json:"review,omitempty"`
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
	Review          *bool              `json:"review,omitempty"`   // the comment layer, on or off
	Visibility      *string            `json:"visibility,omitempty"`
	Label           string             `json:"label,omitempty"`
	ExpectedVersion int                `json:"expected_version,omitempty"`
	BaseVersion     int                `json:"base_version,omitempty"`
	KeepStale       bool               `json:"keep_stale,omitempty"`
	Restore         bool               `json:"restore,omitempty"`
	Stage           bool               `json:"stage,omitempty"`
	Files           []FileInput        `json:"files,omitempty"`
	UploadID        string             `json:"upload_id,omitempty"`
	// Mirror deletes the base version's files that the request does not
	// carry, so the new version holds exactly what was sent. REST only.
	Mirror bool `json:"mirror,omitempty"`
	// Resolves are the numbers of the comment threads the new version answers.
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

type EditResult struct {
	URL        string         `json:"url"`
	Version    int            `json:"version"`
	VersionURL string         `json:"version_url"`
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

type CreateManifest struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Visibility  string            `json:"visibility,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Review      bool              `json:"review,omitempty"`
	Label       string            `json:"label,omitempty"`
}

type PublishRequest struct {
	Version int `json:"version"`
	// Resolves are the numbers of the comment threads the version answers.
	Resolves []int `json:"resolves,omitempty"`
}

// StaleRequest marks an artifact stale; Grace is a Go duration string.
type StaleRequest struct {
	Grace string `json:"grace,omitempty"`
}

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

// ShareLink is a share link without its token; Prefix names it for revoking.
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
	Password   bool       `json:"password,omitempty"`
	// Comment is true for a link whose holder may comment while the
	// artifact's review is on. Version is the version the link names,
	// which it opens staged too.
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

type ShareLinkList struct {
	Items []ShareLink `json:"items"`
}

type TransferRequest struct {
	Owner string `json:"owner"`
}

type TransferredArtifacts struct {
	Transferred []string `json:"transferred"`
}
