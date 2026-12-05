package mcpserver

import (
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/artifact"
)

func editedFiles(in []artifact.FileEdits) []EditedFile {
	var out []EditedFile
	for _, f := range in {
		e := EditedFile{Path: f.Path, Edits: make([]api.EditOutcome, len(f.Outcomes))}
		for i, o := range f.Outcomes {
			e.Edits[i] = api.EditOutcome(o)
		}
		out = append(out, e)
	}
	return out
}

// WriteResult is the REST API's PublishResult without the full record, which the
// model sent or rarely needs; get_artifact returns it.
type WriteResult struct {
	URL     string `json:"url"`
	Version int    `json:"version"`
	// Unchanged: the files matched, so no version was added. Warnings name what will
	// stop the page rendering as published.
	VersionURL string `json:"version_url,omitempty"`
	// Review: the page carries the comment layer.
	Review           bool       `json:"review,omitempty"`
	Unchanged        bool       `json:"unchanged,omitempty"`
	Staged           bool       `json:"staged,omitempty"`
	Warnings         []string   `json:"warnings,omitempty"`
	Slug             string     `json:"slug"`
	Name             string     `json:"name"`
	Visibility       string     `json:"visibility"`
	PublishedVersion int        `json:"published_version"`
	LatestVersion    int        `json:"latest_version"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	UnpublishedAt    *time.Time `json:"unpublished_at,omitempty"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
	// Comments counts open threads and names those this version changed or no longer
	// holds; omitted when none, and without artifacts:review.
	Comments *api.CommentReport `json:"comments,omitempty"`
	// Note repeats the summary's warning for clients that show only the structured result.
	Note   string            `json:"note,omitempty"`
	Import *api.ImportReport `json:"import,omitempty"`
	Edited []EditedFile      `json:"edited,omitempty"`

	description string
}

// ShareLinkResult's URLs hold the link's secret and are shown only once.
type ShareLinkResult struct {
	URL        string    `json:"url"`
	VersionURL string    `json:"version_url,omitempty"`
	Slug       string    `json:"slug"`
	Visibility string    `json:"visibility"`
	Prefix     string    `json:"prefix"`
	Label      string    `json:"label,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
	Password   bool      `json:"password,omitempty"`
	Comment    bool      `json:"comment,omitempty"`
}

type EditedFile struct {
	Path  string            `json:"path"`
	Edits []api.EditOutcome `json:"edits"`
}

type warned interface{ warningLines() []string }

func (r WriteResult) warningLines() []string { return r.Warnings }

// contentful results bring their own content blocks instead of summary and JSON.
type contentful interface{ content() []mcp.Content }

// resultMeta carries _meta for the preview, shown to the user but not the model.
type resultMeta interface{ meta() mcp.Meta }

func (r WriteResult) meta() mcp.Meta {
	if r.description == "" {
		return nil
	}
	return mcp.Meta{"kazari": map[string]any{"description": r.description}}
}

type EditFileResult struct {
	WriteResult
	Path  string            `json:"path"`
	Edits []api.EditOutcome `json:"edits"`
}

func writeResult(r api.PublishResult) WriteResult {
	a := r.Artifact
	out := WriteResult{
		URL:              r.URL,
		Version:          r.Version,
		VersionURL:       r.VersionURL,
		Review:           a.Review,
		Unchanged:        r.Unchanged,
		Staged:           r.Staged,
		Warnings:         r.Warnings,
		Slug:             a.Slug,
		Name:             a.Name,
		Visibility:       a.Visibility,
		PublishedVersion: a.PublishedVersion,
		LatestVersion:    a.LatestVersion,
		ExpiresAt:        a.ExpiresAt,
		UnpublishedAt:    a.UnpublishedAt,
		DeletedAt:        a.DeletedAt,
		Import:           r.Import,
		description:      a.Description,
	}
	switch {
	case a.DeletedAt != nil:
		out.Note = "The artifact is deleted, so the URL is offline; update_artifact with restore: true brings it back."
	case a.UnpublishedAt != nil:
		out.Note = "Unpublished: the URL is offline until set_visibility public, unlisted or members."
	}
	return out
}

func editFileResult(r api.EditResult) EditFileResult {
	return EditFileResult{
		WriteResult: writeResult(api.PublishResult{URL: r.URL, Version: r.Version, VersionURL: r.VersionURL,
			Staged: r.Staged, Warnings: r.Warnings, Artifact: r.Artifact}),
		Path:  r.Path,
		Edits: r.Edits,
	}
}
