package artifact

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/textedit"
)

// VersionHeader names the version a bundle download holds, which a request
// for the published version does not know in advance.
const VersionHeader = "Kazari-Version"

// SharePath is where a share link opens, on the artifact's host; the gate answers it.
const SharePath = "/" + ReservedDir + "/share"

// View is an artifact as the REST API and the MCP tools return it.
type View struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Owner       string            `json:"owner"`
	Visibility  string            `json:"visibility"`
	Metadata    map[string]string `json:"metadata"`
	URL         string            `json:"url"`
	Review      bool              `json:"review"`
	// Locked: only the owner and admins change it, whatever the write policy.
	Locked bool `json:"locked,omitempty"`
	// OpenThreads is left out when there are none, and for a credential without artifacts:review.
	OpenThreads int `json:"open_threads,omitempty"`
	// Views30d is the page's views over the default range of page views, 30 days or the retention where
	// shorter; left out when there are none, and for a caller who is neither its owner nor an admin.
	Views30d         int64      `json:"views_30d,omitempty"`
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

// VersionView is one immutable snapshot. Staged means it was added without
// being published and has not been published since.
type VersionView struct {
	Number    int        `json:"number"`
	Label     string     `json:"label,omitempty"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	SizeBytes int64      `json:"size_bytes"`
	Staged    bool       `json:"staged,omitempty"`
	URL       string     `json:"url"`
	Files     []FileView `json:"files,omitempty"`
}

type FileView struct {
	Path        string `json:"path"`
	Hash        string `json:"hash"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
}

type Detail struct {
	Artifact View          `json:"artifact"`
	Versions []VersionView `json:"versions"`
	// NextFilesBefore, with file lists, is the files_before of the next page
	// of them: versions below it have no Files yet. Absent on the last page.
	NextFilesBefore int `json:"next_files_before,omitempty"`
}

// PublishResult is returned by create, update and publish. VersionURL pins
// Version. Unchanged means the files matched the latest version, so no
// version was added, and nothing was published; Staged that Version is not
// published, so URL still serves Artifact.PublishedVersion; Warnings say what
// will stop the version rendering as published.
type PublishResult struct {
	URL        string   `json:"url"`
	Version    int      `json:"version"`
	VersionURL string   `json:"version_url"`
	Unchanged  bool     `json:"unchanged,omitempty"`
	Staged     bool     `json:"staged,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	// Comments is left out when it has none, and for a credential without artifacts:review.
	Comments *CommentReport    `json:"comments,omitempty"`
	Artifact View              `json:"artifact"`
	Import   *ImportReportView `json:"import,omitempty"`
}

// CommentReport is what a new version did to the artifact's comments: it counts the
// open threads and names, by number, those whose words the version left changed
// (Moved), no longer holds (Gone) or cannot be judged on, since a script writes them
// (Unknown). Review fills it in.
type CommentReport struct {
	Open    int   `json:"open"`
	Moved   []int `json:"moved,omitempty"`
	Gone    []int `json:"gone,omitempty"`
	Unknown []int `json:"unknown,omitempty"`
}

type ImportReportView struct {
	Source         string         `json:"source"`
	Fetched        int            `json:"fetched"`
	Skipped        []SkippedFetch `json:"skipped"`
	ScriptsRemoved int            `json:"scripts_removed"`
	Notes          []string       `json:"notes"`
	Outline        []Landmark     `json:"outline"`
}

type List struct {
	Items      []View `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// FileBody is a file as a request carries it.
type FileBody struct {
	Path        string `json:"path"`
	Content     string `json:"content,omitempty"`
	Encoding    string `json:"encoding,omitempty"` // "utf8" (default) | "base64"
	ContentType string `json:"content_type,omitempty"`
	// URL names content the server downloads instead of Content.
	URL    string `json:"url,omitempty"`
	Delete bool   `json:"delete,omitempty"`
}

type CreateBody struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Visibility  string            `json:"visibility,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Review      bool              `json:"review,omitempty"`
	Locked      bool              `json:"locked,omitempty"`
	Label       string            `json:"label,omitempty"`
	Files       []FileBody        `json:"files,omitempty"`
	UploadID    string            `json:"upload_id,omitempty"`
	// SourceURL imports a web page as the artifact; Files are added to it.
	SourceURL   string `json:"source_url,omitempty"`
	KeepScripts bool   `json:"keep_scripts,omitempty"`
}

// UpdateBody is the JSON body of PUT /artifacts/{slug}, the
// manifest part of a multipart update, and the input of update_artifact.
type UpdateBody struct {
	Name            *string            `json:"name,omitempty"`
	Description     *string            `json:"description,omitempty"`
	Metadata        map[string]*string `json:"metadata,omitempty"` // null deletes
	Review          *bool              `json:"review,omitempty"`   // the comment layer, on or off
	Locked          *bool              `json:"locked,omitempty"`   // only the owner and admins change it
	Visibility      *string            `json:"visibility,omitempty"`
	Label           string             `json:"label,omitempty"`
	ExpectedVersion int                `json:"expected_version,omitempty"`
	BaseVersion     int                `json:"base_version,omitempty"`
	KeepStale       bool               `json:"keep_stale,omitempty"`
	Restore         bool               `json:"restore,omitempty"`
	Stage           bool               `json:"stage,omitempty"`
	Files           []FileBody         `json:"files,omitempty"`
	UploadID        string             `json:"upload_id,omitempty"`
	// Mirror deletes the base version's files that the request does not
	// carry, so the new version holds exactly what was sent. REST only.
	Mirror bool `json:"mirror,omitempty"`
	// Resolves are the numbers of the comment threads the new version answers.
	Resolves []int `json:"resolves,omitempty"`
}

// EditBody is the JSON body of POST /artifacts/{slug}/edit: edits to one
// text file of the latest version, published as a new version unless Stage.
type EditBody struct {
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
	Artifact   View           `json:"artifact"`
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
	Locked      bool              `json:"locked,omitempty"`
	Label       string            `json:"label,omitempty"`
}

type PublishBody struct {
	Version int `json:"version"`
	// Resolves are the numbers of the comment threads the version answers.
	Resolves []int `json:"resolves,omitempty"`
}

// StaleBody marks an artifact stale; Grace is a Go duration string.
type StaleBody struct {
	Grace string `json:"grace,omitempty"`
}

type StaleResult struct {
	StaleAt   time.Time `json:"stale_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Artifact  View      `json:"artifact"`
}

// PruneBody is the body of POST /artifacts/{slug}/versions/prune: keep
// the Keep newest versions, the published one and the staged ones newer
// than it, and delete the rest.
type PruneBody struct {
	Keep   int  `json:"keep"`
	DryRun bool `json:"dry_run,omitempty"`
}

// DeletedVersions answers a version deletion or a prune: the numbers
// deleted, oldest first, or with DryRun the ones a prune would delete.
type DeletedVersions struct {
	Deleted  []int `json:"deleted"`
	DryRun   bool  `json:"dry_run,omitempty"`
	Artifact View  `json:"artifact"`
}

// ShareLinkView is a share link without its token; Prefix names it for revoking.
type ShareLinkView struct {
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

// ShareLinkBody is POST /artifacts/{slug}/share-links. ExpiresIn is a
// duration such as 72h or 7d; empty means DefaultShareLinkTTL, or the
// instance's longest where that is shorter. Password, when set, must
// be given before the link opens the page. Comment lets the link's holder
// comment, and Version names a version the link opens even while staged.
type ShareLinkBody struct {
	Label     string `json:"label,omitempty"`
	ExpiresIn string `json:"expires_in,omitempty"`
	Password  string `json:"password,omitempty"`
	Comment   bool   `json:"comment,omitempty"`
	Version   int    `json:"version,omitempty"`
}

// CreatedShareLink carries the link's URL, which holds its token, exactly
// once.
type CreatedShareLink struct {
	URL       string        `json:"url"`
	ShareLink ShareLinkView `json:"share_link"`
	Artifact  View          `json:"artifact"`
}

type ShareLinkList struct {
	Items []ShareLinkView `json:"items"`
}

type TransferBody struct {
	Owner string `json:"owner"`
}

type Transferred struct {
	Transferred []string `json:"transferred"`
}

// Links builds public URLs; URL takes a host label ("demo" or "demo--v3") and returns that host's root URL.
type Links struct {
	URL func(sub string) string
}

func (l Links) ArtifactURL(slug string) string {
	if l.URL == nil {
		return ""
	}
	return l.URL(slug)
}

func (l Links) VersionURL(slug string, n int) string {
	if l.URL == nil {
		return ""
	}
	return l.URL(slug + VersionSeparator + strconv.Itoa(n))
}

func (l Links) Artifact(a *Artifact) View {
	md := a.Metadata
	if md == nil {
		md = map[string]string{}
	}
	return View{
		Slug:             a.Slug,
		Name:             a.Name,
		Description:      a.Description,
		Owner:            a.OwnerHandle,
		Visibility:       string(a.Visibility),
		Metadata:         md,
		URL:              l.ArtifactURL(a.Slug),
		Review:           a.Review,
		Locked:           a.Locked,
		PublishedVersion: a.PublishedVersion,
		LatestVersion:    a.LatestVersion,
		SizeBytes:        a.SizeBytes,
		StaleAt:          a.StaleAt,
		ExpiresAt:        a.ExpiresAt,
		UnpublishedAt:    a.UnpublishedAt,
		DeletedAt:        a.DeletedAt,
		PurgedAt:         a.PurgedAt,
		CreatedAt:        a.CreatedAt,
		UpdatedAt:        a.UpdatedAt,
	}
}

func (l Links) Artifacts(p ListPage) List {
	out := List{Items: make([]View, 0, len(p.Items)), NextCursor: p.NextCursor}
	for i := range p.Items {
		out.Items = append(out.Items, l.Artifact(&p.Items[i]))
	}
	return out
}

func (l Links) Version(slug string, v Version) VersionView {
	out := VersionView{
		Number:    v.Number,
		Label:     v.Label,
		CreatedBy: v.CreatedBy,
		CreatedAt: v.CreatedAt,
		SizeBytes: v.SizeBytes,
		Staged:    v.Staged,
		URL:       l.VersionURL(slug, v.Number),
	}
	for _, f := range v.Files {
		out.Files = append(out.Files, f.View())
	}
	return out
}

func (f File) View() FileView {
	return FileView{Path: f.Path, Hash: f.Hash, Size: f.Size, ContentType: f.ContentType}
}

func (l Links) Detail(a *Artifact, vs []Version) Detail {
	d := Detail{Artifact: l.Artifact(a), Versions: make([]VersionView, 0, len(vs))}
	for _, v := range vs {
		d.Versions = append(d.Versions, l.Version(a.Slug, v))
	}
	return d
}

// Result: version 0 means the published version.
func (l Links) Result(a *Artifact, version int) PublishResult {
	if version == 0 {
		version = a.PublishedVersion
	}
	return PublishResult{URL: l.ArtifactURL(a.Slug), Version: version, VersionURL: l.VersionURL(a.Slug, version),
		Artifact: l.Artifact(a)}
}

func (l Links) Published(a *Artifact, v *Version) PublishResult {
	res := l.Result(a, v.Number)
	res.Unchanged = v.Unchanged
	res.Staged = v.Staged
	res.Warnings = v.Warnings
	return res
}

func (l Links) Imported(a *Artifact, v *Version, r *ImportReport) PublishResult {
	res := l.Published(a, v)
	res.Import = r.View()
	return res
}

func (r *ImportReport) View() *ImportReportView {
	return &ImportReportView{
		Source:         r.Source,
		Fetched:        r.Fetched,
		Skipped:        append([]SkippedFetch{}, r.Skipped...),
		ScriptsRemoved: r.ScriptsRemoved,
		Notes:          append([]string{}, r.Notes...),
		Outline:        append([]Landmark{}, r.Outline...),
	}
}

func (l Links) ShareURL(slug, token string) string {
	return shareURL(l.ArtifactURL(slug), token)
}

// LinkURL opens on the host of the version the link names, else the latest host.
func (l Links) LinkURL(slug string, sl *ShareLink, token string) string {
	if sl.Version != 0 {
		return shareURL(l.VersionURL(slug, sl.Version), token)
	}
	return l.ShareURL(slug, token)
}

func shareURL(root, token string) string {
	return strings.TrimSuffix(root, "/") + SharePath + "?" + url.Values{"token": {token}}.Encode()
}

// View computes Active at now.
func (sl *ShareLink) View(now time.Time) ShareLinkView {
	return ShareLinkView{
		Prefix:     sl.Prefix,
		Label:      sl.Label,
		CreatedBy:  sl.CreatedBy,
		CreatedAt:  sl.CreatedAt,
		ExpiresAt:  sl.ExpiresAt,
		RevokedAt:  sl.RevokedAt,
		LastUsedAt: sl.LastUsedAt,
		Uses:       sl.Uses,
		Active:     sl.Active(now),
		Password:   sl.HasPassword,
		Comment:    sl.MayComment,
		Version:    sl.Version,
	}
}

func ShareLinkListOf(ls []ShareLink, now time.Time) ShareLinkList {
	out := ShareLinkList{Items: make([]ShareLinkView, 0, len(ls))}
	for i := range ls {
		out.Items = append(out.Items, ls[i].View(now))
	}
	return out
}

func (l Links) CreatedShareLink(a *Artifact, sl *ShareLink, token string, now time.Time) CreatedShareLink {
	return CreatedShareLink{URL: l.LinkURL(a.Slug, sl, token), ShareLink: sl.View(now), Artifact: l.Artifact(a)}
}

func (l Links) Edit(a *Artifact, v *Version, path string, outs []textedit.Outcome) EditResult {
	r := EditResult{URL: l.ArtifactURL(a.Slug), Version: v.Number, VersionURL: l.VersionURL(a.Slug, v.Number),
		Staged: v.Staged, Path: path,
		Edits: make([]EditOutcome, 0, len(outs)), Warnings: v.Warnings, Artifact: l.Artifact(a)}
	for _, o := range outs {
		r.Edits = append(r.Edits, EditOutcome(o))
	}
	return r
}

func (l Links) Stale(a *Artifact) StaleResult {
	r := StaleResult{Artifact: l.Artifact(a)}
	if a.StaleAt != nil {
		r.StaleAt = *a.StaleAt
	}
	if a.ExpiresAt != nil {
		r.ExpiresAt = *a.ExpiresAt
	}
	return r
}
