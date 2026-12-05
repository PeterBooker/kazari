// Package present converts domain types to the api wire types and domain errors
// to HTTP statuses, so the REST API and the MCP server agree.
package present

import (
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/preflight"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/textedit"
	"github.com/PeterBooker/kazari/internal/update"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
)

// Links builds public URLs. URL takes a host label ("demo" or "demo--v3")
// and returns the root URL of that host, e.g. https://demo.art.example.com/.
type Links struct {
	URL func(sub string) string
	// Review says the instance keeps comments, so an artifact has a review
	// address to name.
	Review bool
}

// ArtifactURL is the URL of a slug's published version.
func (l Links) ArtifactURL(slug string) string {
	if l.URL == nil {
		return ""
	}
	return l.URL(slug)
}

// VersionURL is the pinned URL of one version.
func (l Links) VersionURL(slug string, n int) string {
	if l.URL == nil {
		return ""
	}
	return l.URL(slug + artifact.VersionSeparator + strconv.Itoa(n))
}

// Artifact converts an artifact record.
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
		ReviewURL:        l.reviewOf(a.Slug, 0),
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

// Artifacts converts a list page.
func (l Links) Artifacts(p artifact.ListPage) api.ArtifactList {
	out := api.ArtifactList{Items: make([]api.Artifact, 0, len(p.Items)), NextCursor: p.NextCursor}
	for i := range p.Items {
		out.Items = append(out.Items, l.Artifact(&p.Items[i]))
	}
	return out
}

// Version converts a version.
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

// File converts a file entry.
func File(f artifact.File) api.File {
	return api.File{Path: f.Path, Hash: f.Hash, Size: f.Size, ContentType: f.ContentType}
}

// Detail converts an artifact with its versions.
func (l Links) Detail(a *artifact.Artifact, vs []artifact.Version) api.ArtifactDetail {
	d := api.ArtifactDetail{Artifact: l.Artifact(a), Versions: make([]api.Version, 0, len(vs))}
	for _, v := range vs {
		d.Versions = append(d.Versions, l.Version(a.Slug, v))
	}
	return d
}

// Result converts the outcome of a create, update or publish; version 0 means the
// published version.
func (l Links) Result(a *artifact.Artifact, version int) api.PublishResult {
	if version == 0 {
		version = a.PublishedVersion
	}
	return api.PublishResult{URL: l.ArtifactURL(a.Slug), Version: version, VersionURL: l.VersionURL(a.Slug, version),
		ReviewURL: l.reviewOf(a.Slug, 0), Artifact: l.Artifact(a)}
}

// Published is Result for the version a create or update returned, with
// what that publish found.
func (l Links) Published(a *artifact.Artifact, v *artifact.Version) api.PublishResult {
	res := l.Result(a, v.Number)
	res.Unchanged = v.Unchanged
	res.Staged = v.Staged
	res.Warnings = v.Warnings
	if v.Staged {
		res.ReviewURL = l.reviewOf(a.Slug, v.Number)
	}
	return res
}

// Imported is Published with the import report attached.
func (l Links) Imported(a *artifact.Artifact, v *artifact.Version, r *artifact.ImportReport) api.PublishResult {
	res := l.Published(a, v)
	res.Import = Import(r)
	return res
}

// Import converts an import report, with empty lists rather than null.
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

// ReviewURL is the URL of the review host of a version, 0 for the
// published one, where the page is served with its comments. It is "" for
// a slug too long to have one.
func (l Links) ReviewURL(slug string, version int) string {
	label, ok := artifact.ReviewLabel(slug, version)
	if l.URL == nil || !ok {
		return ""
	}
	return l.URL(label)
}

// reviewOf is ReviewURL on an instance that keeps comments, "" on any other.
func (l Links) reviewOf(slug string, version int) string {
	if !l.Review {
		return ""
	}
	return l.ReviewURL(slug, version)
}

// ShareURL is the URL that opens a share link: the gate's share path on
// the artifact's latest host, with the token.
func (l Links) ShareURL(slug, token string) string {
	return shareURL(l.ArtifactURL(slug), token)
}

// LinkURL is the URL that opens share link sl with its token where the
// link is for: the review host when it carries the right to comment, else
// the host of the version it names, else the latest host.
func (l Links) LinkURL(slug string, sl *artifact.ShareLink, token string) string {
	switch {
	case sl.MayComment:
		return shareURL(l.ReviewURL(slug, sl.Version), token)
	case sl.Version != 0:
		return shareURL(l.VersionURL(slug, sl.Version), token)
	}
	return l.ShareURL(slug, token)
}

func shareURL(root, token string) string {
	return strings.TrimSuffix(root, "/") + gate.SharePath + "?" + url.Values{"token": {token}}.Encode()
}

// ShareLink converts a share link; Active is its state at now.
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

// ShareLinks converts a listing of share links.
func ShareLinks(ls []artifact.ShareLink, now time.Time) api.ShareLinkList {
	out := api.ShareLinkList{Items: make([]api.ShareLink, 0, len(ls))}
	for i := range ls {
		out.Items = append(out.Items, ShareLink(&ls[i], now))
	}
	return out
}

// CreatedShareLink converts a new link and its token for the artifact a.
func (l Links) CreatedShareLink(a *artifact.Artifact, sl *artifact.ShareLink, token string, now time.Time) api.CreatedShareLink {
	return api.CreatedShareLink{URL: l.LinkURL(a.Slug, sl, token), ShareLink: ShareLink(sl, now), Artifact: l.Artifact(a)}
}

// ParseDuration reads a duration given on the wire: a Go duration such as
// 72h, led by whole weeks and days if wanted, such as 2w, 14d or 1d12h.
// Empty is 0. field names the input in the error, which is
// ErrInvalidArgument.
func ParseDuration(field, s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	d, ok := parseLongDuration(s)
	if !ok || d <= 0 {
		return 0, artifact.Errorf(artifact.ErrInvalidArgument, "%s %q must be a positive duration such as 72h, 14d or 2w", field, s)
	}
	return d, nil
}

// maxUnits keeps a week or day count within time.Duration's range.
const maxUnits = 10000

func parseLongDuration(s string) (time.Duration, bool) {
	var total time.Duration
	for _, u := range []struct {
		suffix byte
		unit   time.Duration
	}{{'w', 7 * 24 * time.Hour}, {'d', 24 * time.Hour}} {
		i := strings.IndexByte(s, u.suffix)
		if i <= 0 {
			continue
		}
		n, err := strconv.Atoi(s[:i])
		if err != nil || n < 0 || n > maxUnits || strings.ContainsAny(s[:i], "+-") {
			return 0, false
		}
		total += time.Duration(n) * u.unit
		s = s[i+1:]
	}
	if s == "" {
		return total, true
	}
	if s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 || d > math.MaxInt64-total {
		return 0, false
	}
	return total + d, true
}

// ParseOverlap is ParseDuration for a value that may be zero ("0", "0s"):
// the overlap of a key rotation. Empty is def.
func ParseOverlap(field, s string, def time.Duration) (time.Duration, error) {
	switch s = strings.TrimSpace(s); s {
	case "":
		return def, nil
	case "0", "0s", "0h", "0d":
		return 0, nil
	}
	return ParseDuration(field, s)
}

// RequireShare refuses a principal without artifacts:share that names a
// visibility: the scope covers who can open an artifact, and without it a
// new page gets the instance's default and no call changes one.
func RequireShare(p auth.Principal, visibility string) error {
	if visibility == "" || p.HasScope(auth.ScopeShare) {
		return nil
	}
	return artifact.Errorf(artifact.ErrForbidden,
		"scope %q required to set visibility: this credential cannot choose who opens a page; without visibility the "+
			"artifact keeps its own, and a new one gets the instance default, so check with the person who asked first",
		auth.ScopeShare)
}

// Edit converts the outcome of an edit of path that produced version.
func (l Links) Edit(a *artifact.Artifact, v *artifact.Version, path string, outs []textedit.Outcome) api.EditResult {
	review := l.reviewOf(a.Slug, 0)
	if v.Staged {
		review = l.reviewOf(a.Slug, v.Number)
	}
	r := api.EditResult{URL: l.ArtifactURL(a.Slug), Version: v.Number, VersionURL: l.VersionURL(a.Slug, v.Number),
		ReviewURL: review, Staged: v.Staged, Path: path,
		Edits: make([]api.EditOutcome, 0, len(outs)), Warnings: v.Warnings, Artifact: l.Artifact(a)}
	for _, o := range outs {
		r.Edits = append(r.Edits, api.EditOutcome(o))
	}
	return r
}

// Stale converts the outcome of MarkStale.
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

// Upload converts an upload record.
func Upload(u *upload.Upload, maxChunk, maxTotal int64) api.Upload {
	return api.Upload{UploadID: u.ID, ExpiresAt: u.ExpiresAt, MaxChunkBytes: maxChunk, MaxTotalBytes: maxTotal}
}

// ArchiveURL is where an upload's archive is PUT; base is the REST root,
// e.g. https://api.art.example.com/v1. The token travels in the query, as
// presigned URLs do everywhere, so one plain URL is all a shell needs.
func ArchiveURL(base, id, token string) string {
	return strings.TrimSuffix(base, "/") + "/uploads/" + url.PathEscape(id) + "/archive?token=" + url.QueryEscape(token)
}

// Chunk converts a staged file after a chunk was appended.
func Chunk(f upload.StagedFile) api.ChunkResult {
	return api.ChunkResult{Path: f.Path, BytesReceived: f.Bytes}
}

// User converts a user.
func User(u *user.User) api.User {
	return api.User{
		Handle:      u.Handle,
		Email:       u.Email,
		DisplayName: u.DisplayName,
		Role:        string(u.Role),
		QuotaBytes:  u.QuotaBytes,
		DisabledAt:  u.DisabledAt,
		CreatedAt:   u.CreatedAt,

		IdentityRefusedAt: u.IdentityRefusedAt,
	}
}

// WithAccount adds how the person signs in to their wire type.
func WithAccount(u api.User, a user.Account) api.User {
	u.Password, u.Invited, u.Keys, u.LastActiveAt = a.HasPassword, a.Invited, a.LiveKeys, a.LastActive()
	u.RecoveryCodes, u.Passkeys = a.RecoveryCodes, a.Passkeys
	return u
}

// AccountLinkURL is the address on the apex that a link's token opens. The
// token travels in the query string, which the access log and the spans
// leave out, never in the path.
func (l Links) AccountLinkURL(purpose user.Purpose, token string) string {
	return l.URL("") + "account/" + string(purpose) + "?token=" + url.QueryEscape(token)
}

// Link converts a link without its token.
func Link(l *user.Link) api.Link {
	return api.Link{
		ID:        l.ID,
		User:      l.UserHandle,
		Purpose:   string(l.Purpose),
		RevokeAll: l.RevokeAll,
		CreatedBy: l.CreatedBy,
		CreatedAt: l.CreatedAt,
		ExpiresAt: l.ExpiresAt,
	}
}

// CreatedLink converts a link that was just made, with its address.
func (l Links) CreatedLink(link *user.Link, token string) api.CreatedLink {
	return api.CreatedLink{Link: Link(link), URL: l.AccountLinkURL(link.Purpose, token)}
}

// Ready converts a readiness report.
func Ready(r preflight.Report) api.Ready {
	out := api.Ready{Ready: !r.Failed(), CheckedAt: r.At, Checks: make([]api.Check, 0, len(r.Findings))}
	for _, f := range r.Findings {
		out.Checks = append(out.Checks, api.Check{Check: f.Check, Status: string(f.Status), Detail: f.Detail})
	}
	return out
}

// Identity converts a linked identity.
func Identity(id user.Identity) api.Identity {
	out := api.Identity{Issuer: id.Issuer, Subject: id.Subject, Email: id.EmailAtLogin}
	if !id.LastLoginAt.IsZero() {
		out.LastLoginAt = &id.LastLoginAt
	}
	return out
}

// Update converts the update check's last answer, nil while it has none.
func Update(r update.Result) *api.Update {
	if r.CheckedAt.IsZero() {
		return nil
	}
	return &api.Update{Latest: r.Latest, Newer: r.Newer, CheckedAt: r.CheckedAt}
}

// Key converts an API key (never the secret).
func Key(k *user.APIKey) api.APIKey {
	scopes := k.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return api.APIKey{
		Prefix:     k.Prefix,
		Label:      k.Label,
		Scopes:     scopes,
		Slugs:      k.Slugs,
		IssuedBy:   k.IssuedBy,
		LastUsedAt: k.LastUsedAt,
		ExpiresAt:  k.ExpiresAt,
		RevokedAt:  k.RevokedAt,
		CreatedAt:  k.CreatedAt,
	}
}

// Me converts a principal.
func Me(p auth.Principal, used int64) api.Me {
	scopes := p.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return api.Me{Handle: p.Handle, Admin: p.Admin, Role: p.Role, Scopes: scopes, Source: p.Source, Slugs: p.Slugs, ExpiresAt: p.ExpiresAt,
		QuotaBytes: p.QuotaBytes, UsedBytes: used}
}

// Actor converts a principal to the artifact service's caller.
func Actor(p auth.Principal) artifact.Actor {
	return artifact.Actor{Handle: p.Handle, Admin: p.Admin, QuotaBytes: p.QuotaBytes, Credential: credential(p),
		CanDelete: p.HasScope(auth.ScopeDelete), Slugs: p.Slugs,
		Operator: p.Source == auth.SourceAdminToken || p.Source == auth.SourceLocal}
}

// credential names p's credential in the audit trail: "api_key:<prefix>",
// "oauth:<id>", or the source alone ("admin_token") without a key id.
func credential(p auth.Principal) string {
	switch {
	case p.Source == "":
		return p.KeyID
	case p.KeyID == "":
		return p.Source
	case strings.HasPrefix(p.KeyID, p.Source+":"):
		return p.KeyID
	}
	return p.Source + ":" + p.KeyID
}

// Job converts a scheduler status.
func Job(s scheduler.JobStatus) api.JobStatus {
	return api.JobStatus{Name: s.Name, Every: s.Every.String(), LastRun: s.LastRun, LastError: s.LastError, NextRun: s.NextRun, Running: s.Running}
}

// dateLayout is how a day is written on the wire.
const dateLayout = time.DateOnly

func viewTotals(t views.Totals) api.ViewTotals {
	return api.ViewTotals{Views: t.Views, Visitors: t.Visitors, MemberViews: t.MemberViews, LinkViews: t.LinkViews}
}

func viewDays(days []views.DayTotals) []api.ViewDay {
	out := make([]api.ViewDay, 0, len(days))
	for _, d := range days {
		out = append(out, api.ViewDay{Day: d.Day.Format(dateLayout), ViewTotals: viewTotals(d.Totals)})
	}
	return out
}

// ViewSummary converts the instance's views. The wire range names its last
// day, not the day after it.
func ViewSummary(s *views.Summary) api.ViewSummary {
	out := api.ViewSummary{
		From: s.From.Format(dateLayout), To: s.To.AddDate(0, 0, -1).Format(dateLayout),
		Days: viewDays(s.Days), Totals: viewTotals(s.Totals), Top: make([]api.ArtifactViewTotals, 0, len(s.Top)),
	}
	for _, a := range s.Top {
		out.Top = append(out.Top, api.ArtifactViewTotals{Slug: a.Slug, ViewTotals: viewTotals(a.Totals)})
	}
	return out
}

// ArtifactViews converts one artifact's views.
func ArtifactViews(r *views.Report) api.ArtifactViews {
	out := api.ArtifactViews{
		Slug: r.Slug, From: r.From.Format(dateLayout), To: r.To.AddDate(0, 0, -1).Format(dateLayout),
		Days: viewDays(r.Days), Totals: viewTotals(r.Totals),
		Files: make([]api.ViewFile, 0, len(r.Files)), Readers: make([]api.ViewReader, 0, len(r.Readers)),
	}
	for _, f := range r.Files {
		out.Files = append(out.Files, api.ViewFile{Path: f.Path, Views: f.Views})
	}
	for _, rd := range r.Readers {
		out.Readers = append(out.Readers, api.ViewReader{Handle: rd.Handle, Name: rd.Name, FirstAt: rd.FirstAt, LastAt: rd.LastAt, Views: rd.Views})
	}
	return out
}

// AuditEvent converts an audit row.
func AuditEvent(e audit.Event) api.AuditEvent {
	return api.AuditEvent{At: e.At, Actor: e.Actor, Action: e.Action, Slug: e.Slug, Subject: e.Subject, Details: e.Details}
}

// Error maps a domain error to an HTTP status and wire error. Unknown
// errors become 500 internal with a generic message so nothing leaks.
func Error(err error) (int, api.Error) {
	if om, ok := errors.AsType[*upload.OffsetMismatchError](err); ok {
		cur := om.Current
		return http.StatusConflict, api.Error{Code: api.CodeOffsetMismatch, Message: om.Error(), Current: &cur}
	}
	if code, msg, ok := errcode.Public(err); ok {
		return statusFor(code), api.Error{Code: code, Message: msg}
	}
	if mbe, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return http.StatusRequestEntityTooLarge, api.Error{Code: api.CodeTooLarge, Message: "request body exceeds " + bytesize.Format(mbe.Limit)}
	}
	return http.StatusInternalServerError, api.Error{Code: api.CodeInternal, Message: "internal error"}
}

// PageCode is the error code an HTML page's status stands for on its
// request's span, in the API's vocabulary, so a trace reads the same
// whichever surface failed. A 2xx or 3xx has none.
func PageCode(status int) string {
	switch {
	case status < http.StatusBadRequest:
		return ""
	case status == http.StatusUnauthorized:
		return api.CodeUnauthorized
	case status == http.StatusForbidden:
		return api.CodeForbidden
	case status == http.StatusNotFound:
		return api.CodeNotFound
	case status == http.StatusTooManyRequests:
		return api.CodeRateLimited
	case status >= http.StatusInternalServerError:
		return api.CodeInternal
	}
	return api.CodeInvalidArgument
}

// Publisher converts a trusted publisher.
func Publisher(p *publisher.Publisher) api.Publisher {
	return api.Publisher{
		ID: p.ID, Issuer: p.Issuer, Repository: p.Repository, RepositoryID: p.RepositoryID, Handle: p.Handle,
		Slugs: p.Slugs, Scopes: p.Scopes, TTL: publisher.FormatTTL(p.TTL), CreatedBy: p.CreatedBy, CreatedAt: p.CreatedAt,
		LastUsedAt: p.LastUsedAt,
	}
}

func statusFor(code string) int {
	switch code {
	case api.CodeNotFound, api.CodeVersionNotFound, api.CodeFileNotFound, api.CodeUploadNotFound, api.CodeLinkNotFound,
		api.CodeThreadNotFound, api.CodeReviewDisabled:
		return http.StatusNotFound
	case api.CodeSlugTaken, api.CodeOffsetMismatch, api.CodeAnchorMismatch, api.CodePublishedNotLatest,
		api.CodeHandleTaken, api.CodeEmailTaken, api.CodeLastAdmin, api.CodeSetupDone, api.CodeJobRunning, api.CodeBackupRunning,
		api.CodeThreadClaimed:
		return http.StatusConflict
	case api.CodeVersionConflict:
		return http.StatusPreconditionFailed
	case api.CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case api.CodeTooManyFiles, api.CodeInvalidSlug, api.CodeInvalidPath, api.CodeInvalidMetadata, api.CodeInvalidArgument,
		api.CodeEditNotFound, api.CodeEditAmbiguous, api.CodeDigestMismatch:
		return http.StatusUnprocessableEntity
	case api.CodeQuotaExceeded, api.CodeTooManyUploads, api.CodeTooManyKeys, api.CodeCommentLimit:
		return http.StatusForbidden
	case api.CodeForbidden:
		return http.StatusForbidden
	case api.CodeUnauthorized:
		return http.StatusUnauthorized
	case api.CodeGone:
		return http.StatusGone
	case api.CodeRateLimited:
		return http.StatusTooManyRequests
	case api.CodeFetchFailed:
		return http.StatusBadGateway
	case api.CodeBusy:
		return http.StatusServiceUnavailable
	case api.CodeNoSpace:
		return http.StatusInsufficientStorage
	}
	return http.StatusInternalServerError
}

// OpenThreads puts, in each artifact, how many open comment threads counts
// has for its slug.
func OpenThreads(items []api.Artifact, counts map[string]int) {
	for i := range items {
		items[i].OpenThreads = counts[items[i].Slug]
	}
}

// CommentReport converts what a version did to an artifact's open threads,
// nil for an artifact that has none.
func CommentReport(r review.Report) *api.CommentReport {
	if r.Open == 0 {
		return nil
	}
	return &api.CommentReport{Open: r.Open, Moved: r.Moved, Gone: r.Gone, Unknown: r.Unknown}
}

// ReviewActor is the principal as the review service takes it: an agent
// working with the person's credential when agent is set, the person
// otherwise.
func ReviewActor(p auth.Principal, agent bool) review.Actor {
	kind := review.AuthorMember
	if agent {
		kind = review.AuthorAgent
	}
	return review.Actor{Actor: Actor(p), Kind: kind}
}

// Thread converts a thread for the actor who asked, whose own claim is
// marked; a claim that ran out before now is left out.
func Thread(t *review.Thread, actor review.Actor, now time.Time) api.Thread {
	out := api.Thread{
		Slug: t.Slug, Number: t.Number, Status: t.Status(), Version: t.Version, Path: t.Path, Anchor: anchor(t.Anchor),
		Comments: make([]api.Comment, 0, len(t.Comments)), CommentCount: t.CommentCount,
		CreatedAt: t.CreatedAt, ResolvedAt: t.ResolvedAt, ResolvedIn: t.ResolvedIn,
	}
	if p := t.Placement; p != nil {
		out.Placement = &api.Placement{Version: p.Version, State: p.State}
		if p.State == review.Moved && p.Anchor.Quote != nil {
			out.Placement.Quote = new(api.AnchorQuote(*p.Anchor.Quote))
		}
	}
	for _, c := range t.Comments {
		out.Comments = append(out.Comments, api.Comment{
			ID: c.ID, Kind: c.Kind, Body: c.Body, CreatedAt: c.CreatedAt, EditedAt: c.EditedAt, Deleted: c.DeletedAt != nil,
			Author: api.CommentAuthor{Kind: c.Author.Kind, Name: c.Author.Name, Handle: c.Author.Handle,
				Link: c.Author.Link, LinkPrefix: c.Author.LinkPrefix},
		})
	}
	if c := t.Claim; c.Held(now) {
		out.Claim = &api.Claim{By: c.Handle, Until: c.Until, Mine: c.Credential != "" && c.Credential == actor.Credential}
	}
	return out
}

func anchor(a review.Anchor) api.Anchor {
	out := api.Anchor{Kind: a.Kind, Hash: a.Hash}
	if a.Quote != nil {
		out.Quote = new(api.AnchorQuote(*a.Quote))
	}
	if a.Element != nil {
		out.Element = new(api.AnchorElement(*a.Element))
	}
	if a.Point != nil {
		out.Point = new(api.AnchorPoint(*a.Point))
	}
	if a.Viewport != nil {
		out.Viewport = new(api.AnchorViewport(*a.Viewport))
	}
	return out
}

// Threads converts threads as Thread does.
func Threads(ts []review.Thread, actor review.Actor, now time.Time) []api.Thread {
	out := make([]api.Thread, 0, len(ts))
	for i := range ts {
		out = append(out, Thread(&ts[i], actor, now))
	}
	return out
}
