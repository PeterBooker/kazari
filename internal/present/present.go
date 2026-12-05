// Package present converts domain types and errors to the api wire types,
// so the REST API and the MCP server agree.
package present

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/textedit"
)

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
	return l.URL(slug + artifact.VersionSeparator + strconv.Itoa(n))
}

func (l Links) Artifact(a *artifact.Artifact) api.Artifact {
	md := a.Metadata
	if md == nil {
		md = map[string]string{}
	}
	return api.Artifact{
		Slug:             a.Slug,
		Name:             a.Name,
		Description:      a.Description,
		Owner:            a.OwnerHandle,
		Visibility:       string(a.Visibility),
		Metadata:         md,
		URL:              l.ArtifactURL(a.Slug),
		Review:           a.Review,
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

func (l Links) Artifacts(p artifact.ListPage) api.ArtifactList {
	out := api.ArtifactList{Items: make([]api.Artifact, 0, len(p.Items)), NextCursor: p.NextCursor}
	for i := range p.Items {
		out.Items = append(out.Items, l.Artifact(&p.Items[i]))
	}
	return out
}

func (l Links) Version(slug string, v artifact.Version) api.Version {
	out := api.Version{
		Number:    v.Number,
		Label:     v.Label,
		CreatedBy: v.CreatedBy,
		CreatedAt: v.CreatedAt,
		SizeBytes: v.SizeBytes,
		Staged:    v.Staged,
		URL:       l.VersionURL(slug, v.Number),
	}
	for _, f := range v.Files {
		out.Files = append(out.Files, File(f))
	}
	return out
}

func File(f artifact.File) api.File {
	return api.File{Path: f.Path, Hash: f.Hash, Size: f.Size, ContentType: f.ContentType}
}

func (l Links) Detail(a *artifact.Artifact, vs []artifact.Version) api.ArtifactDetail {
	d := api.ArtifactDetail{Artifact: l.Artifact(a), Versions: make([]api.Version, 0, len(vs))}
	for _, v := range vs {
		d.Versions = append(d.Versions, l.Version(a.Slug, v))
	}
	return d
}

// Result: version 0 means the published version.
func (l Links) Result(a *artifact.Artifact, version int) api.PublishResult {
	if version == 0 {
		version = a.PublishedVersion
	}
	return api.PublishResult{URL: l.ArtifactURL(a.Slug), Version: version, VersionURL: l.VersionURL(a.Slug, version),
		Artifact: l.Artifact(a)}
}

func (l Links) Published(a *artifact.Artifact, v *artifact.Version) api.PublishResult {
	res := l.Result(a, v.Number)
	res.Unchanged = v.Unchanged
	res.Staged = v.Staged
	res.Warnings = v.Warnings
	return res
}

func (l Links) Imported(a *artifact.Artifact, v *artifact.Version, r *artifact.ImportReport) api.PublishResult {
	res := l.Published(a, v)
	res.Import = Import(r)
	return res
}

func Import(r *artifact.ImportReport) *api.ImportReport {
	out := &api.ImportReport{
		Source:         r.Source,
		Fetched:        r.Fetched,
		Skipped:        make([]api.SkippedFetch, 0, len(r.Skipped)),
		ScriptsRemoved: r.ScriptsRemoved,
		Notes:          append([]string{}, r.Notes...),
		Outline:        make([]api.Landmark, 0, len(r.Outline)),
	}
	for _, s := range r.Skipped {
		out.Skipped = append(out.Skipped, api.SkippedFetch(s))
	}
	for _, l := range r.Outline {
		out.Outline = append(out.Outline, api.Landmark(l))
	}
	return out
}

func (l Links) ShareURL(slug, token string) string {
	return shareURL(l.ArtifactURL(slug), token)
}

// LinkURL opens on the host of the version the link names, else the latest host.
func (l Links) LinkURL(slug string, sl *artifact.ShareLink, token string) string {
	if sl.Version != 0 {
		return shareURL(l.VersionURL(slug, sl.Version), token)
	}
	return l.ShareURL(slug, token)
}

func shareURL(root, token string) string {
	return strings.TrimSuffix(root, "/") + gate.SharePath + "?" + url.Values{"token": {token}}.Encode()
}

// ShareLink computes Active at now.
func ShareLink(sl *artifact.ShareLink, now time.Time) api.ShareLink {
	return api.ShareLink{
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

func ShareLinks(ls []artifact.ShareLink, now time.Time) api.ShareLinkList {
	out := api.ShareLinkList{Items: make([]api.ShareLink, 0, len(ls))}
	for i := range ls {
		out.Items = append(out.Items, ShareLink(&ls[i], now))
	}
	return out
}

func (l Links) CreatedShareLink(a *artifact.Artifact, sl *artifact.ShareLink, token string, now time.Time) api.CreatedShareLink {
	return api.CreatedShareLink{URL: l.LinkURL(a.Slug, sl, token), ShareLink: ShareLink(sl, now), Artifact: l.Artifact(a)}
}

func (l Links) Edit(a *artifact.Artifact, v *artifact.Version, path string, outs []textedit.Outcome) api.EditResult {
	r := api.EditResult{URL: l.ArtifactURL(a.Slug), Version: v.Number, VersionURL: l.VersionURL(a.Slug, v.Number),
		Staged: v.Staged, Path: path,
		Edits: make([]api.EditOutcome, 0, len(outs)), Warnings: v.Warnings, Artifact: l.Artifact(a)}
	for _, o := range outs {
		r.Edits = append(r.Edits, api.EditOutcome(o))
	}
	return r
}

func (l Links) Stale(a *artifact.Artifact) api.StaleResult {
	r := api.StaleResult{Artifact: l.Artifact(a)}
	if a.StaleAt != nil {
		r.StaleAt = *a.StaleAt
	}
	if a.ExpiresAt != nil {
		r.ExpiresAt = *a.ExpiresAt
	}
	return r
}
