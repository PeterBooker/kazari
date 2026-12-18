package httpapi

import (
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/fetch"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/intake"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/textedit"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
)

// UserDeps fields are required unless noted.
type UserDeps struct {
	Artifacts  *artifact.Service
	ShareLinks *artifact.ShareLinks
	Uploads    *upload.Service
	Users      *user.Service
	Auth       auth.Authenticator // API keys and OAuth tokens, already chained
	Links      artifact.Links
	Logger     *slog.Logger
	// Writes is shared with the MCP server so a key has one write budget; nil disables it.
	Writes *ratelimit.Limiter
	// IPs limits each client IP before authentication; nil disables it.
	IPs *ratelimit.Limiter
	// Fetch downloads files named by url; nil refuses them.
	Fetch *fetch.Client
	// Publishers gives CI jobs keys for their OIDC tokens; nil leaves the
	// route out.
	Publishers *publisher.Service
	// Routes are served beside the API's own, under the same guard.
	Routes *httpx.Registry
	// Comments shows the comment layer on the artifact routes; nil shows none.
	Comments Comments
	// Views shows page views on the artifact routes; nil shows none.
	Views ViewCounter
}

type UserOptions struct {
	// MaxBodyBytes caps the multipart stream, a bundle's uncompressed size and a JSON body with inline files (in base64). Default: MaxVersionBytes plus 1 MiB.
	MaxBodyBytes int64
	// Limits cap the files one request names by url, and are echoed in POST
	// /v1/uploads. MaxChunkBytes caps one upload chunk; its default is the
	// upload service's.
	artifact.Limits
	// TempDir holds spilled multipart bundles and archives. Default: os.TempDir().
	TempDir string
	// APIBaseURL is the REST root an upload's archive URL is built on, e.g.
	// https://api.<base>/v1.
	APIBaseURL string
	// Now decides whether a share link is active. Default: time.Now.
	Now func() time.Time
	// Skill is the SKILL.md served at GET /v1/skill; empty answers 404.
	Skill     string
	Telemetry instrument.Providers
}

func (o UserOptions) withDefaults(d UserDeps) UserOptions {
	if o.MaxChunkBytes <= 0 {
		o.MaxChunkBytes = d.Uploads.MaxChunkBytes()
	}
	o.Limits = o.Limits.WithDefaults()
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = o.MaxVersionBytes + 1<<20
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

type userAPI struct {
	base
	d      UserDeps
	o      UserOptions
	intake *intake.Intake
}

// NewUserAPI: every route requires a bearer credential and, except /me, an artifacts: scope.
func NewUserAPI(d UserDeps, o UserOptions) http.Handler {
	o = o.withDefaults(d)
	if d.Comments == nil {
		d.Comments = noComments{}
	}
	if d.Views == nil {
		d.Views = noViews{}
	}
	h := &userAPI{base: newBase(d.Logger, d.Links, o.Telemetry), d: d, o: o,
		intake: intake.New(intake.Deps{Uploads: d.Uploads, Fetch: d.Fetch, Logger: d.Logger},
			intake.Options{Limits: o.Limits})}

	mux := http.NewServeMux()
	for _, rt := range append(h.routes(), d.Routes.Routes()...) {
		mux.Handle(rt.Pattern, h.Guard(rt, d.Writes))
	}

	var protected http.Handler = h.Fallback(mux)
	protected = auth.RequireBearer(d.Auth, auth.Options{Telemetry: o.Telemetry, Logger: d.Logger})(protected)
	// A pattern with a method matches that method alone, so any other request for the path falls through to the protected handler and gets its 401.
	open := http.NewServeMux()
	receive := h.Serve(h.receiveArchive)
	open.HandleFunc("PUT /v1/uploads/{id}/archive", func(w http.ResponseWriter, r *http.Request) {
		// Never reaches jsonFallback, which reports the route of requests past the bearer check.
		middleware.SetRoute(r.Context(), r.Pattern)
		receive.ServeHTTP(w, r)
	})
	if d.Publishers != nil {
		// The job has no key yet: its CI token is the credential.
		exchange := h.Serve(h.ciKey)
		open.HandleFunc("POST /v1/ci/key", func(w http.ResponseWriter, r *http.Request) {
			middleware.SetRoute(r.Context(), r.Pattern)
			exchange.ServeHTTP(w, r)
		})
	}
	open.Handle("/", protected)
	return h.Limit(d.IPs, ratelimit.IPKey)(open)
}

func (h *userAPI) routes() []httpx.Route {
	scoped := func(pattern, scope string, write bool, fn httpx.HandlerFunc) httpx.Route {
		return httpx.Route{Pattern: pattern, Scope: scope, Write: write, Handler: fn}
	}
	read := func(pattern string, fn httpx.HandlerFunc) httpx.Route {
		return scoped(pattern, auth.ScopeRead, false, fn)
	}
	write := func(pattern string, fn httpx.HandlerFunc) httpx.Route {
		return scoped(pattern, auth.ScopeWrite, true, fn)
	}
	share := func(pattern string, fn httpx.HandlerFunc) httpx.Route {
		return scoped(pattern, auth.ScopeShare, true, fn)
	}
	return []httpx.Route{
		write("POST /v1/artifacts", h.createArtifact),
		read("GET /v1/artifacts", h.listArtifacts),
		read("GET /v1/artifacts/{slug}", h.getArtifact),
		write("PUT /v1/artifacts/{slug}", h.updateArtifact),
		// A visibility-only change takes artifacts:share, as set_visibility does; update decides.
		scoped("PATCH /v1/artifacts/{slug}", "", true, h.patchArtifact),
		scoped("DELETE /v1/artifacts/{slug}", auth.ScopeDelete, true, h.deleteArtifact),
		write("POST /v1/artifacts/{slug}/edit", h.editFile),
		write("POST /v1/artifacts/{slug}/publish", h.publish),
		write("DELETE /v1/artifacts/{slug}/versions/{n}", h.deleteVersion),
		write("POST /v1/artifacts/{slug}/versions/prune", h.pruneVersions),
		write("POST /v1/artifacts/{slug}/stale", h.markStale),
		write("DELETE /v1/artifacts/{slug}/stale", h.unmarkStale),
		read("GET /v1/artifacts/{slug}/files/{path...}", h.readFile),
		read("GET /v1/artifacts/{slug}/bundle", h.downloadBundle),
		share("POST /v1/artifacts/{slug}/share-links", h.createShareLink),
		read("GET /v1/artifacts/{slug}/share-links", h.listShareLinks),
		share("DELETE /v1/artifacts/{slug}/share-links/{prefix}", h.revokeShareLink),
		write("POST /v1/uploads", h.beginUpload),
		write("PATCH /v1/uploads/{id}/files/{path...}", h.uploadChunk),
		write("DELETE /v1/uploads/{id}", h.abortUpload),
		read("GET /v1/skill", h.skill),
		scoped("GET /v1/me", "", false, h.me),
		scoped("GET /v1/me/keys", "", false, h.myKeys),
		scoped("POST /v1/me/keys", "", true, h.issueMyKey),
		scoped("DELETE /v1/me/keys/{prefix}", "", true, h.revokeMyKey),
		scoped("POST /v1/me/keys/{prefix}/rotate", "", true, h.rotateMyKey),
	}
}

func mediaType(r *http.Request) string {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return "application/json"
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return ""
	}
	return mt
}

func unsupported() error {
	return &httpx.StatusError{Status: http.StatusUnsupportedMediaType, Code: errcode.InvalidArgument,
		Message: "Content-Type must be application/json or multipart/form-data"}
}

func (h *userAPI) createArtifact(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	switch mediaType(r) {
	case "application/json":
		return h.createJSON(w, r, p)
	case "multipart/form-data":
		return h.createMultipart(w, r, p)
	}
	return unsupported()
}

func (h *userAPI) jsonFilesLimit() int64 { return intake.EncodedLen(h.o.MaxBodyBytes) }

func (h *userAPI) createJSON(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req artifact.CreateBody
	if err := httpx.DecodeJSON(w, r, h.jsonFilesLimit(), &req, false); err != nil {
		return err
	}
	if err := artifact.RequireShare(p, req.Visibility); err != nil {
		return err
	}
	if err := artifact.RequireLock(p, lockSet(req.Locked)); err != nil {
		return err
	}
	if req.SourceURL != "" && req.UploadID != "" {
		return httpx.Invalid("source_url cannot be combined with upload_id")
	}
	files, done, err := h.intake.Files(r.Context(), intake.Call{Owner: p.Handle, UploadID: req.UploadID,
		Files: intake.FromWire(req.Files), Create: true})
	if err != nil {
		return err
	}
	if req.SourceURL != "" {
		defer done(false)
		a, v, rep, err := h.d.Artifacts.Import(r.Context(), artifact.ActorOf(p), artifact.ImportRequest{
			URL:         req.SourceURL,
			Slug:        req.Slug,
			Name:        req.Name,
			Description: req.Description,
			Visibility:  artifact.Visibility(req.Visibility),
			Metadata:    req.Metadata,
			Review:      req.Review,
			Locked:      req.Locked,
			Label:       req.Label,
			KeepScripts: req.KeepScripts,
			Files:       files,
		})
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusCreated, h.links.Imported(a, v, rep))
		return nil
	}
	err = h.create(w, r, p, artifact.CreateRequest{
		Slug:        req.Slug,
		Name:        req.Name,
		Description: req.Description,
		Visibility:  artifact.Visibility(req.Visibility),
		Metadata:    req.Metadata,
		Review:      req.Review,
		Locked:      req.Locked,
		Label:       req.Label,
		Files:       files,
	})
	done(err == nil)
	return err
}

func (h *userAPI) createMultipart(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	r.Body = http.MaxBytesReader(w, r.Body, h.o.MaxBodyBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		return httpx.Invalid("malformed multipart body: %v", err)
	}
	var m artifact.CreateManifest
	if err := readManifest(mr, &m); err != nil {
		return err
	}
	if err := artifact.RequireShare(p, m.Visibility); err != nil {
		return err
	}
	if err := artifact.RequireLock(p, lockSet(m.Locked)); err != nil {
		return err
	}
	b, err := h.nextBundle(mr)
	if err != nil {
		return err
	}
	if b == nil {
		return httpx.Invalid("a multipart create needs a bundle part")
	}
	defer h.closeBundle(r.Context(), b)
	return h.create(w, r, p, artifact.CreateRequest{
		Slug:        m.Slug,
		Name:        m.Name,
		Description: m.Description,
		Visibility:  artifact.Visibility(m.Visibility),
		Metadata:    m.Metadata,
		Review:      m.Review,
		Locked:      m.Locked,
		Label:       m.Label,
		Files:       stripTopDir(b.files),
	})
}

func (h *userAPI) create(w http.ResponseWriter, r *http.Request, p auth.Principal, req artifact.CreateRequest) error {
	a, v, err := h.d.Artifacts.Create(r.Context(), artifact.ActorOf(p), req)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, h.links.Published(a, v))
	return nil
}

func (h *userAPI) listArtifacts(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	q, err := listQuery(r)
	if err != nil {
		return err
	}
	page, err := h.d.Artifacts.List(r.Context(), artifact.ActorOf(p), q)
	if err != nil {
		return err
	}
	out := h.links.Artifacts(page)
	if err := annotate(r.Context(), h.d.Comments, h.d.Views, p, out.Items); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *userAPI) getArtifact(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	withFiles, err := httpx.QueryBool(r, "files")
	if err != nil {
		return err
	}
	a, versions, err := h.d.Artifacts.Get(r.Context(), artifact.ActorOf(p), r.PathValue("slug"))
	if err != nil {
		return err
	}
	next := 0
	if withFiles {
		before, err := httpx.QueryInt(r, "files_before")
		if err != nil {
			return err
		}
		if next, err = h.d.Artifacts.ListFiles(r.Context(), versions, before); err != nil {
			return err
		}
	}
	d := h.links.Detail(a, versions)
	d.NextFilesBefore = next
	one := []artifact.View{d.Artifact}
	if err := annotate(r.Context(), h.d.Comments, h.d.Views, p, one); err != nil {
		return err
	}
	d.Artifact = one[0]
	w.Header().Set("ETag", strconv.Quote(strconv.Itoa(a.LatestVersion)))
	httpx.WriteJSON(w, http.StatusOK, d)
	return nil
}

func (h *userAPI) updateArtifact(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var (
		req    artifact.UpdateBody
		bundle *bundle
	)
	create, err := httpx.QueryBool(r, "create")
	if err != nil {
		return err
	}
	switch mediaType(r) {
	case "application/json":
		if err := httpx.DecodeJSON(w, r, h.jsonFilesLimit(), &req, false); err != nil {
			return err
		}
	case "multipart/form-data":
		r.Body = http.MaxBytesReader(w, r.Body, h.o.MaxBodyBytes)
		mr, err := r.MultipartReader()
		if err != nil {
			return httpx.Invalid("malformed multipart body: %v", err)
		}
		if err := readManifest(mr, &req); err != nil {
			return err
		}
		if bundle, err = h.nextBundle(mr); err != nil {
			return err
		}
		defer h.closeBundle(r.Context(), bundle)
	default:
		return unsupported()
	}
	call := intake.Call{Owner: p.Handle, UploadID: req.UploadID, Files: intake.FromWire(req.Files)}
	if bundle != nil {
		call.Bundle = bundle.files
		if req.Mirror {
			call.Bundle = stripTopDir(call.Bundle)
		}
	}
	files, done, err := h.intake.Files(r.Context(), call)
	if err != nil {
		return err
	}
	if create {
		created, err := h.createAbsent(w, r, p, req, files)
		if created || err != nil {
			done(created && err == nil)
			return err
		}
	}
	if req.Mirror {
		if files, err = h.mirror(r, p, &req, files); err != nil {
			done(false)
			return err
		}
	}
	err = h.update(w, r, p, req, files)
	done(err == nil)
	return err
}

// createAbsent reports false, writing nothing, when the artifact exists, so the PUT updates it.
func (h *userAPI) createAbsent(w http.ResponseWriter, r *http.Request, p auth.Principal, req artifact.UpdateBody, files []artifact.FileInput) (bool, error) {
	slug := r.PathValue("slug")
	expected, err := expectedVersion(r, req.ExpectedVersion)
	if err != nil || expected != 0 || req.BaseVersion != 0 || req.Restore || req.Stage {
		return false, err
	}
	_, _, err = h.d.Artifacts.Get(r.Context(), artifact.ActorOf(p), slug)
	switch {
	case err == nil:
		return false, nil
	case !errors.Is(err, artifact.ErrNotFound) && !errors.Is(err, artifact.ErrGone):
		return false, err
	}
	if !p.HasScope(auth.ScopeWrite) {
		return false, artifact.Errorf(artifact.ErrForbidden, "scope %q required", auth.ScopeWrite)
	}
	cr := artifact.CreateRequest{Slug: slug, Label: req.Label, Files: files}
	if req.Name != nil {
		cr.Name = *req.Name
	}
	if req.Description != nil {
		cr.Description = *req.Description
	}
	if req.Review != nil {
		cr.Review = *req.Review
	}
	if req.Locked != nil {
		if err := artifact.RequireLock(p, req.Locked); err != nil {
			return false, err
		}
		cr.Locked = *req.Locked
	}
	if req.Visibility != nil {
		if err := artifact.RequireShare(p, *req.Visibility); err != nil {
			return false, err
		}
		cr.Visibility = artifact.Visibility(*req.Visibility)
	}
	for k, v := range req.Metadata {
		if v == nil {
			continue
		}
		if cr.Metadata == nil {
			cr.Metadata = map[string]string{}
		}
		cr.Metadata[k] = *v
	}
	err = h.create(w, r, p, cr)
	if errors.Is(err, artifact.ErrSlugTaken) {
		if _, _, gerr := h.d.Artifacts.Get(r.Context(), artifact.ActorOf(p), slug); gerr == nil {
			// Created concurrently since the check above.
			return false, nil
		}
	}
	return true, err
}

// mirror deletes base files the request lacks. It expects the version it read, so a
// concurrent version fails with version_conflict instead of keeping files meant to go.
func (h *userAPI) mirror(r *http.Request, p auth.Principal, req *artifact.UpdateBody, files []artifact.FileInput) ([]artifact.FileInput, error) {
	a, versions, err := h.d.Artifacts.Get(r.Context(), artifact.ActorOf(p), r.PathValue("slug"))
	if err != nil {
		return nil, err
	}
	expected, err := expectedVersion(r, req.ExpectedVersion)
	if err != nil {
		return nil, err
	}
	if expected == 0 {
		req.ExpectedVersion = a.LatestVersion
	}
	base := req.BaseVersion
	if base == 0 {
		base = a.LatestVersion
	}
	if _, err := h.d.Artifacts.ListFiles(r.Context(), versions, base+1); err != nil {
		return nil, err
	}
	keep := make(map[string]bool, len(files))
	for _, f := range files {
		if !f.Delete {
			keep[f.Path] = true
		}
	}
	for _, v := range versions {
		if v.Number != base {
			continue
		}
		for _, f := range v.Files {
			if !keep[f.Path] {
				files = append(files, artifact.FileInput{Path: f.Path, Delete: true})
				keep[f.Path] = true
			}
		}
	}
	return files, nil
}

func (h *userAPI) patchArtifact(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req artifact.UpdateBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, false); err != nil {
		return err
	}
	if len(req.Files) > 0 || req.UploadID != "" || req.Mirror {
		return httpx.Invalid("PATCH changes fields only; use PUT to change files")
	}
	return h.update(w, r, p, req, nil)
}

// update applies the visibility last; a request that changes only the visibility or the lock needs artifacts:share alone.
func (h *userAPI) update(w http.ResponseWriter, r *http.Request, p auth.Principal, req artifact.UpdateBody, files []artifact.FileInput) error {
	expected, err := expectedVersion(r, req.ExpectedVersion)
	if err != nil {
		return err
	}
	ur := artifact.UpdateRequest{
		Slug:            r.PathValue("slug"),
		Name:            req.Name,
		Description:     req.Description,
		Metadata:        req.Metadata,
		Review:          req.Review,
		Locked:          req.Locked,
		Visibility:      (*artifact.Visibility)(req.Visibility),
		Label:           req.Label,
		ExpectedVersion: expected,
		BaseVersion:     req.BaseVersion,
		KeepStale:       req.KeepStale,
		Restore:         req.Restore,
		Stage:           req.Stage,
		Files:           files,
	}
	if req.Visibility != nil {
		if err := artifact.RequireShare(p, *req.Visibility); err != nil {
			return err
		}
	}
	if err := artifact.RequireLock(p, req.Locked); err != nil {
		return err
	}
	if !ur.AccessOnly() && !p.HasScope(auth.ScopeWrite) {
		return artifact.Errorf(artifact.ErrForbidden, "scope %q required", auth.ScopeWrite)
	}
	if len(req.Resolves) > 0 && len(files) == 0 {
		return httpx.Invalid("resolves names the threads a new version answers, so it needs files")
	}
	if err := h.d.Comments.Answering(r.Context(), p, ur.Slug, req.Resolves); err != nil {
		return err
	}
	a, v, err := h.d.Artifacts.Update(r.Context(), artifact.ActorOf(p), ur)
	if err != nil {
		return err
	}
	res := h.links.Result(a, 0)
	if v != nil {
		res = h.links.Published(a, v)
	}
	if res.Comments, err = h.answered(r, p, a.Slug, res.Version, req.Resolves); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// expectedVersion is the body's expected_version, else If-Match: "<n>"
// (quoted or bare). "*" and an absent header mean no check.
func expectedVersion(r *http.Request, fromBody int) (int, error) {
	if fromBody != 0 {
		return fromBody, nil
	}
	v := strings.TrimSpace(r.Header.Get("If-Match"))
	if v == "" || v == "*" {
		return 0, nil
	}
	v = strings.TrimPrefix(v, "W/")
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = v[1 : len(v)-1]
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, httpx.Invalid("If-Match must be a version number")
	}
	return n, nil
}

func (h *userAPI) editFile(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req artifact.EditBody
	if err := httpx.DecodeJSON(w, r, h.o.MaxBodyBytes, &req, false); err != nil {
		return err
	}
	expected, err := expectedVersion(r, req.ExpectedVersion)
	if err != nil {
		return err
	}
	edits := make([]textedit.Edit, len(req.Edits))
	for i, e := range req.Edits {
		edits[i] = textedit.Edit(e)
	}
	if err := h.d.Comments.Answering(r.Context(), p, r.PathValue("slug"), req.Resolves); err != nil {
		return err
	}
	a, v, outs, err := h.d.Artifacts.Edit(r.Context(), artifact.ActorOf(p), artifact.EditRequest{
		Slug:            r.PathValue("slug"),
		Path:            req.Path,
		Edits:           edits,
		Label:           req.Label,
		ExpectedVersion: expected,
		BaseVersion:     req.BaseVersion,
		KeepStale:       req.KeepStale,
		Stage:           req.Stage,
	})
	if err != nil {
		return err
	}
	clean, _ := artifact.ValidatePath(req.Path) // valid: Edit accepted it
	res := h.links.Edit(a, v, clean, outs)
	if res.Comments, err = h.answered(r, p, a.Slug, res.Version, req.Resolves); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (h *userAPI) skill(w http.ResponseWriter, _ *http.Request, _ auth.Principal) error {
	if h.o.Skill == "" {
		return artifact.Errorf(artifact.ErrNotFound, "this instance serves no skill")
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/markdown; charset=utf-8")
	hdr.Set("Cache-Control", "private, no-cache")
	hdr.Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, h.o.Skill)
	return nil
}

func (h *userAPI) createShareLink(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req artifact.ShareLinkBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, true); err != nil {
		return err
	}
	ttl, err := artifact.ParseDuration("expires_in", req.ExpiresIn)
	if err != nil {
		return err
	}
	actor, slug := artifact.ActorOf(p), r.PathValue("slug")
	l, token, err := h.d.ShareLinks.Create(r.Context(), actor, slug, artifact.LinkRequest{Label: req.Label, TTL: ttl,
		Password: req.Password, Comment: req.Comment, Version: req.Version})
	if err != nil {
		return err
	}
	a, _, err := h.d.Artifacts.Get(r.Context(), actor, slug)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, h.links.CreatedShareLink(a, l, token, h.o.Now()))
	return nil
}

func (h *userAPI) listShareLinks(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	ls, err := h.d.ShareLinks.ListShareLinks(r.Context(), artifact.ActorOf(p), r.PathValue("slug"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, artifact.ShareLinkListOf(ls, h.o.Now()))
	return nil
}

func (h *userAPI) revokeShareLink(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	err := h.d.ShareLinks.RevokeShareLink(r.Context(), artifact.ActorOf(p), r.PathValue("slug"), r.PathValue("prefix"))
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *userAPI) deleteArtifact(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	hard, err := httpx.QueryBool(r, "hard")
	if err != nil {
		return err
	}
	if err := h.d.Artifacts.Delete(r.Context(), artifact.ActorOf(p), r.PathValue("slug"), hard); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *userAPI) publish(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req artifact.PublishBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, false); err != nil {
		return err
	}
	if req.Version < 1 {
		return httpx.Invalid("version must be a positive version number")
	}
	if err := h.d.Comments.Answering(r.Context(), p, r.PathValue("slug"), req.Resolves); err != nil {
		return err
	}
	a, err := h.d.Artifacts.Publish(r.Context(), artifact.ActorOf(p), r.PathValue("slug"), req.Version)
	if err != nil {
		return err
	}
	res := h.links.Result(a, req.Version)
	if res.Comments, err = h.answered(r, p, a.Slug, res.Version, req.Resolves); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (h *userAPI) deleteVersion(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		return httpx.Invalid("the version must be a positive version number")
	}
	a, err := h.d.Artifacts.DeleteVersion(r.Context(), artifact.ActorOf(p), r.PathValue("slug"), n)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, artifact.DeletedVersions{Deleted: []int{n}, Artifact: h.links.Artifact(a)})
	return nil
}

func (h *userAPI) pruneVersions(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req artifact.PruneBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, false); err != nil {
		return err
	}
	a, deleted, err := h.d.Artifacts.PruneVersions(r.Context(), artifact.ActorOf(p), r.PathValue("slug"), req.Keep, req.DryRun)
	if err != nil {
		return err
	}
	if deleted == nil {
		deleted = []int{}
	}
	httpx.WriteJSON(w, http.StatusOK, artifact.DeletedVersions{Deleted: deleted, DryRun: req.DryRun, Artifact: h.links.Artifact(a)})
	return nil
}

func (h *userAPI) markStale(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req artifact.StaleBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, true); err != nil {
		return err
	}
	var grace time.Duration
	if req.Grace != "" {
		d, err := artifact.ParseDuration("grace", req.Grace)
		if err != nil || d <= 0 {
			return httpx.Invalid("grace must be a positive duration such as 72h, 3d or 2w")
		}
		grace = d
	}
	a, err := h.d.Artifacts.MarkStale(r.Context(), artifact.ActorOf(p), r.PathValue("slug"), grace)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, h.links.Stale(a))
	return nil
}

func (h *userAPI) unmarkStale(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	a, err := h.d.Artifacts.UnmarkStale(r.Context(), artifact.ActorOf(p), r.PathValue("slug"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, h.links.Result(a, 0))
	return nil
}

func (h *userAPI) readFile(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	version, err := httpx.QueryInt(r, "version")
	if err != nil {
		return err
	}
	anchors, err := httpx.QueryBool(r, "anchors")
	if err != nil {
		return err
	}
	f, rc, err := h.d.Artifacts.OpenFile(r.Context(), artifact.ActorOf(p), r.PathValue("slug"), r.PathValue("path"), version)
	if err != nil {
		return err
	}
	defer rc.Close()
	if anchors {
		return writeAnchored(w, f, rc)
	}
	ct := f.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	name := path.Base(f.Path)
	disposition := mime.FormatMediaType("inline", map[string]string{"filename": name})
	if disposition == "" {
		disposition = "inline"
	}
	hdr := w.Header()
	hdr.Set("Content-Type", ct)
	hdr.Set("ETag", `"`+f.Hash+`"`)
	setUntrustedHeaders(hdr)
	hdr.Set("Content-Disposition", disposition)
	http.ServeContent(w, r, name, time.Time{}, rc)
	return nil
}

// writeAnchored streams from the blob: the anchored text can be several times the file's size, and a stalled client keeps the handler running.
func writeAnchored(w http.ResponseWriter, f artifact.File, rc io.ReadSeeker) error {
	text, err := textedit.AnchorableText(rc)
	if err != nil {
		return err
	}
	if !text {
		return httpx.Invalid("%s is not UTF-8 text, so it has no line anchors", f.Path)
	}
	if _, err := rc.Seek(0, io.SeekStart); err != nil {
		return err
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/plain; charset=utf-8")
	setUntrustedHeaders(hdr)
	// Any other failed write is the client going away.
	if err := textedit.StreamAnchored(w, rc); errors.Is(err, textedit.ErrFileRead) {
		// Ending normally would pass part of the file off as all of it.
		panic(http.ErrAbortHandler)
	}
	return nil
}

func setUntrustedHeaders(hdr http.Header) {
	hdr.Set("X-Content-Type-Options", "nosniff")
	// Untrusted bytes must never run as a document on the api origin, whatever their stored type.
	hdr.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hdr.Set("Cache-Control", "private, no-cache")
}

func (h *userAPI) beginUpload(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req upload.BeginBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, true); err != nil {
		return err
	}
	if req.ArchiveSHA256 == "" && req.ArchiveBytes == 0 {
		u, err := h.d.Uploads.Begin(r.Context(), p.Handle)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusCreated, u.View(h.o.MaxChunkBytes, h.o.MaxVersionBytes))
		return nil
	}
	u, token, err := h.d.Uploads.BeginArchive(r.Context(), p.Handle, req.ArchiveSHA256, req.ArchiveBytes, req.ArchivePath)
	if err != nil {
		return err
	}
	out := u.View(h.o.MaxChunkBytes, h.o.MaxVersionBytes)
	out.ArchiveURL = upload.ArchiveURL(h.o.APIBaseURL, u.ID, token)
	httpx.WriteJSON(w, http.StatusCreated, out)
	return nil
}

func (h *userAPI) uploadChunk(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	s := r.URL.Query().Get("offset")
	if s == "" {
		return httpx.Invalid("offset is required")
	}
	offset, err := strconv.ParseInt(s, 10, 64)
	if err != nil || offset < 0 {
		return httpx.Invalid("offset must be a non-negative integer")
	}
	ct := r.Header.Get("Content-Type")
	if mt, _, err := mime.ParseMediaType(ct); err == nil && mt == "application/octet-stream" {
		ct = "" // derived from the extension at publish time
	}
	// One byte over lets the service answer too_large, not truncate.
	body := http.MaxBytesReader(w, r.Body, h.o.MaxChunkBytes+1)
	f, err := h.d.Uploads.AppendChunk(r.Context(), p.Handle, r.PathValue("id"), r.PathValue("path"), offset, body, ct)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, f.View())
	return nil
}

func (h *userAPI) abortUpload(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if err := h.d.Uploads.Abort(r.Context(), p.Handle, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *userAPI) ciKey(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	var req publisher.CIKeyBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, false); err != nil {
		return err
	}
	k, secret, err := h.d.Publishers.Exchange(r.Context(), req.Token)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusCreated, user.IssuedKey{Key: secret, APIKey: k.View()})
	return nil
}

func (h *userAPI) me(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	used, err := h.d.Artifacts.Usage(r.Context(), p.Handle)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, user.MeOf(p, used))
	return nil
}

func (h *userAPI) myKeys(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	out := []user.APIKeyView{}
	if p.Source == auth.SourceAPIKey {
		keys, err := h.d.Users.ListKeys(r.Context(), p.Handle)
		if err != nil {
			return err
		}
		for i := range keys {
			out = append(out, keys[i].View())
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// keyHolder admits only API keys on key routes: one made with an OAuth token would outlive its connection, and any connected agent could mint one.
func (h *userAPI) keyHolder(p auth.Principal) error {
	if p.Source != auth.SourceAPIKey {
		return artifact.Errorf(artifact.ErrForbidden,
			"an API key is required: an OAuth connection cannot issue, rotate or revoke keys")
	}
	return nil
}

func (h *userAPI) issueMyKey(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if err := h.keyHolder(p); err != nil {
		return err
	}
	var req user.IssueKeyBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, true); err != nil {
		return err
	}
	expiresIn, err := artifact.ParseDuration("expires_in", req.ExpiresIn)
	if err != nil {
		return err
	}
	k, secret, err := h.d.Users.IssueKey(r.Context(), user.IssueKeyRequest{
		Handle: p.Handle, Label: req.Label, Scopes: req.Scopes, Slugs: req.Slugs, ExpiresIn: expiresIn, With: p.KeyID,
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, user.IssuedKey{Key: secret, APIKey: k.View()})
	return nil
}

func (h *userAPI) revokeMyKey(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if err := h.keyHolder(p); err != nil {
		return err
	}
	ref := user.KeyRef{Handle: p.Handle, Prefix: r.PathValue("prefix"), With: p.KeyID}
	if err := h.d.Users.RevokeKey(r.Context(), ref); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *userAPI) rotateMyKey(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if err := h.keyHolder(p); err != nil {
		return err
	}
	return rotateKey(w, r, h.d.Users, user.KeyRef{Handle: p.Handle, Prefix: r.PathValue("prefix"), With: p.KeyID})
}

// rotateKey serves both rotate routes: the person's own and the admin's.
func rotateKey(w http.ResponseWriter, r *http.Request, users *user.Service, ref user.KeyRef) error {
	var req user.RotateKeyBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, true); err != nil {
		return err
	}
	overlap, err := user.ParseOverlap("overlap", req.Overlap, user.DefaultRotateOverlap)
	if err != nil {
		return err
	}
	k, secret, old, err := users.RotateKey(r.Context(), ref, overlap)
	if err != nil {
		return err
	}
	replaced := old.View()
	httpx.WriteJSON(w, http.StatusCreated, user.IssuedKey{Key: secret, APIKey: k.View(), Replaces: &replaced})
	return nil
}

// lockSet: on create, false is no lock, which needs no scope.
func lockSet(locked bool) *bool {
	if !locked {
		return nil
	}
	return &locked
}
