// Package site serves published artifacts at <slug>.<base> and pinned versions
// at <slug>--v<N>.<base>. A gated artifact is served only once its Gate allows
// the request; the Gate also answers paths under ReservedPrefix.
package site

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/csp"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/headers"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/lru"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/redirects"
	"github.com/PeterBooker/kazari/internal/theme"
	"github.com/PeterBooker/kazari/internal/views"
)

// ResolvePublished and ResolveVersion return artifact.ErrNotFound or
// artifact.ErrVersionNotFound.
type Resolver interface {
	ResolvePublished(ctx context.Context, slug string) (*artifact.Published, error)
	ResolveVersion(ctx context.Context, slug string, n int) (*artifact.Published, error)
	File(ctx context.Context, versionID int64, path string) (artifact.File, bool, error)
	// WorkerControlled reports whether the uploader of the file at path may
	// still change the artifact.
	WorkerControlled(ctx context.Context, versionID int64, path string) (bool, error)
}

// Blobs opens stored content by hash, as blob.FS does.
type Blobs interface {
	Open(ctx context.Context, hash string) (io.ReadSeekCloser, error)
}

type Gate interface {
	// Allow reports whether r may be served p on host (<slug> or <slug>--v<N>)
	// and who was let in; on false it has answered.
	Allow(w http.ResponseWriter, r *http.Request, p *artifact.Published, host string) (gate.Access, bool)
	// Admits reports whether r carries access to p, writing nothing.
	Admits(r *http.Request, p *artifact.Published, host string) (bool, error)
	// Viewer returns who r carries access as, a zero Access for nobody; writes
	// nothing.
	Viewer(r *http.Request, p *artifact.Published, host string) (gate.Access, error)
	// SignIn sends the visitor to sign in and back to path on host, on a page
	// that asks nobody to.
	SignIn(w http.ResponseWriter, r *http.Request, host, path string)
	ServeReserved(w http.ResponseWriter, r *http.Request, p *artifact.Published, host string)
}

type Views interface {
	// Record is given every response with an HTML file and counts the page
	// views.
	Record(r *http.Request, h views.Hit)
}

// ReservedPrefix is left to the Gate on every artifact host; no artifact file
// can live under it (artifact.ReservedDir).
const ReservedPrefix = "/" + artifact.ReservedDir + "/"

const fileRoute = "/{path...}"

// etagHeader is ETag as net/http keys it: Set allocates the canonical form of
// any other spelling on every call.
const etagHeader = "Etag"

// The artifact a request is for, on its server span; version 0 is the published
// host.
const (
	slugKey    = attribute.Key("kazari.artifact.slug")
	versionKey = attribute.Key("kazari.artifact.version")
)

type Options struct {
	BaseDomain string
	// ReservedSlugs are never served even if the store holds them: a slug
	// reserved after creation stops serving, and the handler does not rely on
	// the host router alone.
	ReservedSlugs []string
	// Empty sends none unless the artifact has its own.
	DefaultCSP string
	// kazari.csp metadata adds sources to DefaultCSP for its own files.
	AllowCSPOverride bool
	// kazari.frame_ancestors metadata adds sites to frame-ancestors for its own
	// files.
	AllowEmbedding bool
	NotFoundPage   []byte       // nil uses a built-in page
	GonePage       []byte       // 410 for purged artifacts; nil uses a built-in page
	Logger         *slog.Logger // nil uses slog.Default()
	// ImmutableMaxAge caps caching of pinned versions and of what _headers asks
	// for; zero means MaxImmutableAge. Keep it within the tombstone period, or a
	// freed slug may be answered from the old owner's cache.
	ImmutableMaxAge time.Duration
	// URL returns the public address of a host label, ending in "/"; with it a
	// version host names the published address of each file as canonical. Nil
	// sends no such link.
	URL func(label string) string
	// Without a Gate, gated artifacts and reserved paths are not found: nothing
	// gated is served unchecked.
	Gate Gate
	// Without Reviews or a Gate, no page carries the comment layer.
	Reviews Reviews
	// Admin reports whether handle is an admin, who may delete any comment; nil
	// makes nobody one.
	Admin func(ctx context.Context, handle string) (bool, error)
	// InsecureCookies drops Secure and the __Host- prefix of the guest cookie,
	// for development over plain http.
	InsecureCookies bool
	// ReviewWrites limits comment writes per address per minute; nil sets no
	// limit.
	ReviewWrites *ratelimit.Limiter
	// Requests limits every request to an artifact host per address per minute, a
	// page's files and misses alike; nil sets no limit.
	Requests *ratelimit.Limiter
	Now      func() time.Time
	Views    Views
	// CompressionCache is the budget in bytes of encoded files kept in memory; 0
	// sends every file as stored.
	CompressionCache int64
	// Compressions bounds concurrent compressions (0 is GOMAXPROCS); a request
	// that finds every one taken does not wait.
	Compressions int
	Telemetry    instrument.Providers
}

const scope = "github.com/PeterBooker/kazari/internal/site"

// MaxImmutableAge is the default and the cap of ImmutableMaxAge.
const MaxImmutableAge = 365 * 24 * time.Hour

//go:embed pages/error.html
var errorPageHTML string

// Error pages are inline since an artifact host serves no file of Kazari's. A
// share link that opens nothing gets its own words, since whoever holds one was
// sent it.
var (
	defaultNotFoundPage = errorPage("Not found", "Nothing <b>here</b>",
		"There is no page at this address. It may have moved, been taken offline or never existed; check the address with whoever gave it to you.")
	defaultGonePage = errorPage("Gone", "Removed <b>for good</b>",
		"The page that was at this address has been removed, and nothing brings it back.")
	shareNotFoundPage = errorPage("Link not working", "This link <b>opens nothing</b>",
		"The page it was for is offline for now, or no longer there. Ask the person who sent you the link for a new one.")
)

func errorPage(title string, heading template.HTML, message string) []byte {
	t := template.Must(theme.Templates().New("error").Parse(errorPageHTML))
	var b bytes.Buffer
	if err := t.Execute(&b, struct {
		Title   string
		Heading template.HTML
		Message string
	}{title, heading, message}); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// A gated artifact is cacheGated on every host: no shared cache keeps it, so a
// sign-out or revoked share link applies even to a version the browser has seen
// (the strong ETag keeps that a 304).
const (
	cacheLatest = "no-cache"
	cacheGated  = "private, no-cache"
)

const (
	indexFile = "index.html"
	// markdownIndex stands in for a missing indexFile; index.markdown does not,
	// so a directory costs at most two lookups.
	markdownIndex = "index.md"
	notFoundName  = "404.html"
	htmlExt       = ".html"
	notFoundDepth = 8
)

// evictionScript replaces a service worker and removes itself: the one answer a
// browser acts on, since a failed update check keeps the worker. It has no fetch
// handler.
const evictionScript = `self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.registration.unregister()));
`

type handler struct {
	resolver  Resolver
	blobs     Blobs
	opts      Options
	log       *slog.Logger
	immutable string
	// valImmutable and defaultCSP are shared like valNosniff.
	valImmutable, defaultCSP []string
	// maxAge caps, in seconds, how long a cache keeps a file per a version's
	// _headers, as immutable does for a pinned version.
	maxAge int64
	// shareNotFound is the 404 of the share path: the operator's page when set,
	// else one that speaks of the link.
	shareNotFound []byte
	// comp is nil when compression is off.
	comp        *compressor
	rules       *lru.Cache[string, redirects.Rules]
	fileHeaders *lru.Cache[string, headers.Rules]
	bodyEnds    *lru.Cache[string, int64]
	renders     chan struct{}
	render      func(src []byte, name string) ([]byte, bool)
}

func NewHandler(r Resolver, blobs Blobs, opts Options) http.Handler {
	if opts.NotFoundPage == nil {
		opts.NotFoundPage = defaultNotFoundPage
	}
	if opts.GonePage == nil {
		opts.GonePage = defaultGonePage
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	age := opts.ImmutableMaxAge
	if age <= 0 || age > MaxImmutableAge {
		age = MaxImmutableAge
	}
	immutable := "public, max-age=" + strconv.FormatInt(int64(age/time.Second), 10) + ", immutable"
	shareNotFound := opts.NotFoundPage
	if bytes.Equal(shareNotFound, defaultNotFoundPage) {
		shareNotFound = shareNotFoundPage
	}
	h := &handler{resolver: r, blobs: blobs, opts: opts, log: log, immutable: immutable, shareNotFound: shareNotFound,
		valImmutable: []string{immutable}, defaultCSP: []string{opts.DefaultCSP},
		rules:  lru.New[string, redirects.Rules](rulesCacheEntries, rulesCacheBytes),
		maxAge: int64(age / time.Second), fileHeaders: lru.New[string, headers.Rules](headersCacheEntries, headersCacheBytes),
		renders: make(chan struct{}, markdownRenders), render: renderMarkdown,
		bodyEnds: lru.New[string, int64](bodyEndEntries, bodyEndBytes)}
	if opts.CompressionCache > 0 {
		h.comp = newCompressor(blobs, opts.CompressionCache, opts.Compressions, opts.Telemetry)
	}
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength != 0 {
		// Closing stops net/http waiting, with no deadline, to discard a body
		// the client announces but never sends.
		w.Header().Set("Connection", "close")
	}
	// The gate checks the methods of reserved paths itself (sign-out is a form
	// post).
	reserved := strings.HasPrefix(r.URL.Path, ReservedPrefix)
	if !reserved && r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		h.writeError(w, r, http.StatusMethodNotAllowed)
		return
	}

	// Before the first query: a miss costs more of them than a page does.
	if wait := h.opts.Requests.Reserve(r.Context(), ratelimit.IPKey(r)); wait > 0 {
		w.Header().Set("Retry-After", ratelimit.RetryAfter(wait))
		h.writeError(w, r, http.StatusTooManyRequests)
		return
	}

	at, ok := ParseHost(r.Host, h.opts.BaseDomain)
	if !ok || slices.Contains(h.opts.ReservedSlugs, at.Slug) {
		h.miss(w, r, http.StatusNotFound)
		return
	}
	slug, version := at.Slug, at.Version
	if span := trace.SpanFromContext(r.Context()); span.IsRecording() {
		span.SetAttributes(slugKey.String(slug), versionKey.Int(version))
	}

	p, err := h.resolve(r.Context(), slug, version)
	if err != nil {
		if errors.Is(err, artifact.ErrNotFound) || errors.Is(err, artifact.ErrVersionNotFound) {
			h.miss(w, r, http.StatusNotFound)
			return
		}
		h.internalError(w, r, fmt.Errorf("resolve %s: %w", slug, err))
		return
	}
	if !p.Servable() {
		// An offline artifact is not found on every host, and a members page
		// answers before its gate, so it does not say which versions were
		// deleted.
		if p.PurgedAt != nil || (p.VersionDeleted && p.UnpublishedAt == nil && p.DeletedAt == nil && !p.Visibility.Gated()) {
			h.miss(w, r, http.StatusGone)
			return
		}
		h.miss(w, r, http.StatusNotFound)
		return
	}

	if p.Gated() {
		// A visitor without access ends on the sign-in page, whose policy severs
		// a cross-site opener's window handle. Every answer on this host needs
		// the same policy or the handle tells that opener who has access; set
		// here it covers the gate's and error answers, which get no
		// setCommonHeaders.
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		// Sibling artifact hosts are same-site, so a viewer's Lax cookie rides
		// along when another artifact's page requests this host; same-origin
		// stops the browser handing it the response. Every answer from here on
		// has to carry it, or the page can tell by the refusals whether the
		// visitor has access.
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		// Before anything reads the visitor's cookie: a frame, object or fetch
		// from another host gets the same answer for everyone.
		if middleware.Embedded(r) {
			h.refuseEmbedded(w, r)
			return
		}
	}

	access := gate.Access{Via: gate.ViaPublic}
	host := at.Label()
	if h.opts.Gate == nil {
		if reserved || p.Gated() {
			h.writeError(w, r, http.StatusNotFound)
			return
		}
	} else {
		if reserved && h.reviewed(p) && isReviewPath(r.URL.Path) {
			h.serveReview(w, r, p, host)
			return
		}
		if reserved {
			h.opts.Gate.ServeReserved(w, r, p, host)
			return
		}
		// Ahead of Allow, whose 401 a browser would keep the worker through.
		// Every path gets this answer, so it does not show which files exist.
		if isWorkerScript(r) && p.Gated() {
			admitted, err := h.opts.Gate.Admits(r, p, host)
			if err != nil {
				h.internalError(w, r, fmt.Errorf("check access to %s: %w", host, err))
				return
			}
			if !admitted {
				h.evictWorker(w, r, false)
				return
			}
		}
		// Public pages pass the gate too, which counts them.
		var ok bool
		if access, ok = h.opts.Gate.Allow(w, r, p, host); !ok {
			return
		}
	}

	middleware.SetRoute(r.Context(), fileRoute)
	h.serveVersion(w, r, p, access, version != 0)
}

// revalidates reports whether every load of a page must reach the handler, on a
// version's address too: to count it as a view, or for the review switch to reach
// it. The ETag stays, so asking again costs a 304.
func (h *handler) revalidates() bool {
	return h.opts.Views != nil || h.opts.Reviews != nil && h.opts.Gate != nil
}

// reviewed reports whether p's pages carry the comment layer: review is on, and
// the handler has comments and a Gate.
func (h *handler) reviewed(p *artifact.Published) bool {
	return p.Review && h.opts.Reviews != nil && h.opts.Gate != nil
}

func (h *handler) resolve(ctx context.Context, slug string, version int) (*artifact.Published, error) {
	if version == 0 {
		return h.resolver.ResolvePublished(ctx, slug)
	}
	return h.resolver.ResolveVersion(ctx, slug, version)
}

func (h *handler) serveVersion(w http.ResponseWriter, r *http.Request, p *artifact.Published, access gate.Access, pinned bool) {
	clean, dir, ok := cleanPath(r.URL.Path)
	if !ok {
		h.writeError(w, r, http.StatusNotFound)
		return
	}
	var f artifact.File
	found := false
	var err error
	switch {
	case dir:
		f, found, err = h.index(r, p, clean)
	// The rule files are read, never served.
	case clean != redirects.File && clean != headers.File:
		f, found, err = h.file(r, p, clean)
	}
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	if isWorkerScript(r) {
		// Ahead of the redirect, the SPA route and 404.html, none of which is a
		// script.
		if !found || !javaScript(f.ContentType) || (p.Gated() || p.Review) && scopesReserved(r) {
			h.evictWorker(w, r, false)
			return
		}
		controlled, err := h.resolver.WorkerControlled(r.Context(), p.VersionID, f.Path)
		if err != nil {
			h.internalError(w, r, fmt.Errorf("check worker %s/%s: %w", p.Slug, f.Path, err))
			return
		}
		if !controlled {
			h.evictWorker(w, r, false)
			return
		}
	}
	if found {
		h.serveFile(w, r, p, access, pinned, f)
		return
	}

	// Redirect so relative links in the directory's index resolve against it.
	if !dir {
		_, found, err := h.index(r, p, clean)
		if err != nil {
			h.internalError(w, r, err)
			return
		}
		if found {
			h.redirect(w, r, p, pinned, "/"+clean+"/")
			return
		}
	}

	// Behind the directory, which answered such a path first, so a version with
	// both keeps its addresses. 404.html stays out: at /404 it would answer 200.
	if page, ok := pageName(clean); ok {
		f, found, err := h.file(r, p, page)
		if err != nil {
			h.internalError(w, r, err)
			return
		}
		if found && dir {
			// Relative links in the page resolve against its directory.
			h.redirect(w, r, p, pinned, "/"+clean)
			return
		}
		if found {
			h.serveFile(w, r, p, access, pinned, f)
			return
		}
	}

	// After every file the path could name, so a file wins over a rule.
	handled, err := h.serveRule(w, r, p, access, pinned, clean)
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	if handled {
		return
	}

	// SPA routes have no extension; assets that miss still 404.
	if p.SPA && path.Ext(clean) == "" {
		f, found, err := h.file(r, p, indexFile)
		if err != nil {
			h.internalError(w, r, err)
			return
		}
		if found {
			h.serveFile(w, r, p, access, pinned, f)
			return
		}
	}

	f, found, err = h.notFoundFile(r, p, clean, dir)
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	if found {
		h.serveNotFoundFile(w, r, p, f)
		return
	}
	h.writeError(w, r, http.StatusNotFound)
}

func pageName(clean string) (string, bool) {
	if clean == "" || strings.HasSuffix(clean, htmlExt) || path.Base(clean)+htmlExt == notFoundName {
		return "", false
	}
	return clean + htmlExt, true
}

// index returns the file a directory serves: its index.html, else its index.md.
func (h *handler) index(r *http.Request, p *artifact.Published, dir string) (artifact.File, bool, error) {
	f, found, err := h.file(r, p, path.Join(dir, indexFile))
	if err != nil || found {
		return f, found, err
	}
	return h.file(r, p, path.Join(dir, markdownIndex))
}

// notFoundFile returns the nearest 404.html: its directory's, else the closest
// above.
func (h *handler) notFoundFile(r *http.Request, p *artifact.Published, clean string, dir bool) (artifact.File, bool, error) {
	at := clean
	if !dir {
		at = path.Dir(clean)
	}
	var dirs []string
	if at != "" && at != "." {
		dirs = strings.Split(at, "/")
	}
	// Each directory is a lookup, and the depth of the path is the visitor's.
	for depth := min(len(dirs), notFoundDepth); depth >= 0; depth-- {
		f, found, err := h.file(r, p, path.Join(path.Join(dirs[:depth]...), notFoundName))
		if err != nil || found {
			return f, found, err
		}
	}
	return artifact.File{}, false, nil
}

func (h *handler) file(r *http.Request, p *artifact.Published, name string) (artifact.File, bool, error) {
	f, found, err := h.resolver.File(r.Context(), p.VersionID, name)
	if err != nil {
		return artifact.File{}, false, fmt.Errorf("load %s/%s of version %d: %w", p.Slug, name, p.VersionNumber, err)
	}
	return f, found, nil
}

// cleanPath returns the path without its leading slash ("" for the root) and
// whether it names a directory. ok is false for "..", control characters and
// backslashes, which browsers read as "/" in a Location header.
func cleanPath(p string) (clean string, dir bool, ok bool) {
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f || p[i] == '\\' {
			return "", false, false
		}
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".." {
			return "", false, false
		}
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	dir = strings.HasSuffix(p, "/")
	clean = strings.TrimPrefix(path.Clean(p), "/")
	return clean, dir || clean == "", true
}

func (h *handler) redirect(w http.ResponseWriter, r *http.Request, p *artifact.Published, pinned bool, to string) {
	h.setCommonHeaders(w, p, pinned)
	loc := (&url.URL{Path: to, RawQuery: r.URL.RawQuery}).String()
	w.Header().Set("Location", loc)
	w.WriteHeader(http.StatusMovedPermanently)
}

func (h *handler) serveFile(w http.ResponseWriter, r *http.Request, p *artifact.Published, access gate.Access, pinned bool, f artifact.File) {
	// Ahead of the first header, so a failure leaves none behind.
	own, err := h.ownHeaders(r, p)
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	if markdown(f) {
		// Its answer depends on what the client asks for, also as stored.
		w.Header().Add("Vary", "Accept")
		if wantsHTML(r.Header.Values("Accept")) && h.serveMarkdown(w, r, p, access, pinned, f, own) {
			return
		}
	}
	if h.reviewed(p) && html(f.ContentType) {
		rc, ok := h.open(w, r, p, f)
		if !ok {
			return
		}
		defer rc.Close()
		off, err := h.reviewOffset(f, rc)
		if err != nil {
			h.internalError(w, r, fmt.Errorf("read %s/%s: %w", p.Slug, f.Path, err))
			return
		}
		h.record(r, p, access, f.Path)
		h.serveReviewed(w, r, p, pinned, own, http.StatusOK, contentType(f.ContentType), f.Hash, reviewScript(f.Path), rc, f.Size, off)
		return
	}

	// The answer is chosen ahead of the first header too: the file is opened
	// only for an answer that reads it, and one that cannot be opened still
	// leaves no header behind.
	etag := `"` + f.Hash + `"`
	compress := h.comp != nil && compressible(f.ContentType, f.Size)
	var enc encodedAnswer
	if compress {
		enc = h.chooseEncoded(r, p, f, source{tag: f.Hash, key: f.Hash})
	}
	var rc io.ReadSeekCloser
	if enc.etag == "" && !revalidated(r, etag) {
		var ok bool
		if rc, ok = h.open(w, r, p, f); !ok {
			return
		}
		defer rc.Close()
	}

	h.setCommonHeaders(w, p, pinned)
	hdr := w.Header()
	hdr.Set("Content-Type", contentType(f.ContentType))
	hdr.Set(etagHeader, etag)
	h.setPageHeaders(hdr, r, p, pinned, html(f.ContentType), own)
	// Ahead of the answer, so a 304 counts as the view it is (a 412 too, which
	// is not worth wrapping the writer for).
	if html(f.ContentType) {
		h.record(r, p, access, f.Path)
	}
	if compress {
		// On identity answers too, so a shared cache of a pinned version
		// keeps the representations apart.
		hdr.Add("Vary", "Accept-Encoding")
	}
	switch {
	case enc.etag != "":
		enc.serve(w, r, f.Path)
	case rc == nil:
		// The 304 ServeContent would write, which names no type either.
		hdr.Del("Content-Type")
		w.WriteHeader(http.StatusNotModified)
	default:
		http.ServeContent(w, r, f.Path, time.Time{}, rc)
	}
}

// open answers the request itself when f's blob cannot be opened.
func (h *handler) open(w http.ResponseWriter, r *http.Request, p *artifact.Published, f artifact.File) (io.ReadSeekCloser, bool) {
	rc, err := h.blobs.Open(r.Context(), f.Hash)
	if err != nil {
		h.internalError(w, r, fmt.Errorf("open blob %s for %s/%s: %w", f.Hash, p.Slug, f.Path, err))
		return nil, false
	}
	return rc, true
}

// revalidated reports whether http.ServeContent would answer r with a 304 for a
// file under etag, which it does without reading the file. It takes the plain
// form only, an If-None-Match that is the ETag with no If-Match: ServeContent
// reads every other request itself, so no answer is other than its own. The
// request is a GET or HEAD and a file has no modification time, which keeps the
// request's dates and ranges out of that answer.
func revalidated(r *http.Request, etag string) bool {
	return r.Header.Get("If-Match") == "" && strings.TrimPrefix(r.Header.Get("If-None-Match"), "W/") == etag
}

func (h *handler) record(r *http.Request, p *artifact.Published, access gate.Access, path string) {
	if h.opts.Views == nil {
		return
	}
	h.opts.Views.Record(r, views.Hit{ArtifactID: p.ArtifactID, Path: path, Version: p.VersionNumber, Access: access,
		Referrer: r.Header.Get("Referer"), IP: middleware.ClientIP(r), UA: r.Header.Get("User-Agent")})
}

type source struct {
	// tag names the representation in ETags: the blob's hash, plus a suffix for
	// derived bytes.
	tag string
	// key names it in the cache, including what the bytes were made with.
	key  string
	body []byte
}

// serveEncoded answers with src in the coding the client prefers, under the
// coding's own ETag. It reports false, having written nothing, when the bytes go
// as they are.
func (h *handler) serveEncoded(w http.ResponseWriter, r *http.Request, p *artifact.Published, f artifact.File, src source) bool {
	enc := h.chooseEncoded(r, p, f, src)
	if enc.etag == "" {
		return false
	}
	enc.serve(w, r, f.Path)
	return true
}

// encodedAnswer is an answer in a coding, under the coding's ETag: body in cd,
// or with no coding a 304. The zero value stands for the bytes as they are.
type encodedAnswer struct {
	etag string
	cd   *coding
	body []byte
}

// chooseEncoded chooses the answer to r in a coding of src, the zero value when
// none goes, and writes nothing.
func (h *handler) chooseEncoded(r *http.Request, p *artifact.Published, f artifact.File, src source) encodedAnswer {
	acc := parseAcceptEncoding(r.Header.Values("Accept-Encoding"))
	// Ahead of choosing, so a revalidation never waits for a compression.
	if inm := r.Header.Values("If-None-Match"); len(inm) > 0 {
		for _, cd := range codings {
			if etag := codingETag(src.tag, cd); acc.of(cd.name) > 0 && noneMatch(inm, etag) {
				return encodedAnswer{etag: etag}
			}
		}
	}
	cd, pinned := choose(r.Header, acc, src.tag, h.comp.cached(src.key))
	if cd == nil {
		return encodedAnswer{}
	}
	cd, body := h.encodedBody(r, p, f, src, acc, cd, pinned)
	if cd == nil {
		return encodedAnswer{}
	}
	return encodedAnswer{etag: codingETag(src.tag, cd), cd: cd, body: body}
}

func (a encodedAnswer) serve(w http.ResponseWriter, r *http.Request, name string) {
	hdr := w.Header()
	hdr.Set(etagHeader, a.etag)
	if a.cd == nil {
		hdr.Del("Content-Type")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	hdr.Set("Content-Encoding", a.cd.name)
	// ServeContent sets the length of a range only, when the content is
	// encoded.
	hdr.Set("Content-Length", strconv.Itoa(len(a.body)))
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(a.body))
}

// encodedBody returns f in cd, or when every compression slot is taken, another
// cached coding acc accepts, unless a validator pinned cd. A nil coding means
// the stored bytes.
func (h *handler) encodedBody(r *http.Request, p *artifact.Published, f artifact.File, src source, acc acceptance, cd *coding, pinned bool) (*coding, []byte) {
	ctx := r.Context()
	body, err := h.comp.encoded(ctx, src, cd)
	switch {
	case err == nil:
		return cd, body
	case errors.Is(err, errBusy):
		if !pinned {
			if cd, body := h.comp.anyCached(ctx, acc, src.key); cd != nil {
				return cd, body
			}
		}
		h.comp.busy.Add(ctx, 1)
	case !errors.Is(err, context.Canceled):
		h.log.WarnContext(ctx, "site: compress", "slug", p.Slug, "path", f.Path, "coding", cd.name, "err", err)
	}
	return nil, nil
}

func html(ct string) bool {
	base, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(base), "text/html")
}

// serveNotFoundFile avoids ServeContent, which always answers 200 or 206.
func (h *handler) serveNotFoundFile(w http.ResponseWriter, r *http.Request, p *artifact.Published, f artifact.File) {
	if h.reviewed(p) && html(f.ContentType) {
		rc, ok := h.open(w, r, p, f)
		if !ok {
			return
		}
		defer rc.Close()
		off, err := h.reviewOffset(f, rc)
		if err != nil {
			h.internalError(w, r, fmt.Errorf("read %s/%s: %w", p.Slug, f.Path, err))
			return
		}
		h.serveReviewed(w, r, p, false, nil, http.StatusNotFound, contentType(f.ContentType), f.Hash, reviewScript(f.Path), rc, f.Size, off)
		return
	}

	// As in serveFile, the body is chosen ahead of the first header and the
	// file opened only when it is the body.
	var body io.Reader
	var cd *coding
	size := f.Size
	compress := h.comp != nil && compressible(f.ContentType, f.Size)
	if compress {
		acc := parseAcceptEncoding(r.Header.Values("Accept-Encoding"))
		if first, _ := choose(nil, acc, f.Hash, h.comp.cached(f.Hash)); first != nil {
			var b []byte
			if cd, b = h.encodedBody(r, p, f, source{tag: f.Hash, key: f.Hash}, acc, first, false); cd != nil {
				body, size = bytes.NewReader(b), int64(len(b))
			}
		}
	}
	if cd == nil {
		rc, ok := h.open(w, r, p, f)
		if !ok {
			return
		}
		defer rc.Close()
		body = rc
	}

	h.setErrorHeaders(w, p)
	w.Header().Set("Content-Type", contentType(f.ContentType))
	if compress {
		w.Header().Add("Vary", "Accept-Encoding")
	}
	if cd != nil {
		w.Header().Set("Content-Encoding", cd.name)
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusNotFound)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, body); err != nil && !errors.Is(err, context.Canceled) {
		h.log.WarnContext(r.Context(), "site: copy 404.html", "slug", p.Slug, "err", err)
	}
}

// isWorkerScript reports whether a browser is fetching r's path as a service
// worker script. That request skips any worker the browser holds, so a worker
// cannot answer it itself.
func isWorkerScript(r *http.Request) bool {
	return r.Header.Get("Service-Worker") == "script"
}

// scopesReserved reports whether a worker script at r's path can scope
// ReservedPrefix. A browser caps scope at the script's directory as sent: %2F
// separates nothing.
func scopesReserved(r *http.Request) bool {
	p := r.URL.EscapedPath()
	return strings.HasPrefix(ReservedPrefix, p[:strings.LastIndex(p, "/")+1])
}

// javaScript reports whether a browser accepts ct for a worker; on anything else
// the update check keeps the worker it has.
func javaScript(ct string) bool {
	base, _, _ := strings.Cut(strings.ToLower(ct), ";")
	switch strings.TrimSpace(base) {
	case "text/javascript", "application/javascript", "application/x-javascript",
		"text/ecmascript", "application/ecmascript":
		return true
	}
	return false
}

// miss answers a request for an artifact or version that is not served. A
// worker's update check gets the eviction script; only a purged artifact, which
// no page will come back to, loses the origin's storage.
func (h *handler) miss(w http.ResponseWriter, r *http.Request, status int) {
	if isWorkerScript(r) {
		h.evictWorker(w, r, status == http.StatusGone)
		return
	}
	h.writeError(w, r, status)
}

// evictWorker answers with evictionScript; clear also wipes the origin's
// storage. Live pages never ask for that: a first registration looks like an
// update check, so registering a missing script would wipe visitors' data on
// every load.
func (h *handler) evictWorker(w http.ResponseWriter, r *http.Request, clear bool) {
	h.setErrorHeaders(w, nil)
	hdr := w.Header()
	hdr.Set("Content-Type", "text/javascript; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Content-Length", strconv.Itoa(len(evictionScript)))
	if clear {
		hdr.Set("Clear-Site-Data", `"storage"`)
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, evictionScript)
	}
}

// writeError always uses DefaultCSP: the page is the instance's, not the
// artifact's.
func (h *handler) writeError(w http.ResponseWriter, r *http.Request, status int) {
	var body []byte
	switch {
	case status == http.StatusNotFound && r.URL.Path == gate.SharePath:
		body = h.shareNotFound
	case status == http.StatusNotFound:
		body = h.opts.NotFoundPage
	case status == http.StatusGone:
		body = h.opts.GonePage
	}
	h.setErrorHeaders(w, nil)
	hdr := w.Header()
	if body != nil {
		hdr.Set("Content-Type", "text/html; charset=utf-8")
	} else {
		body = []byte(http.StatusText(status) + "\n")
		hdr.Set("Content-Type", "text/plain; charset=utf-8")
	}
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// refuseEmbedded answers a request for a gated host that a page on another host
// made other than as the load of a page into a tab.
func (h *handler) refuseEmbedded(w http.ResponseWriter, r *http.Request) {
	const body = "This page opens only in a browser tab of its own.\n"
	middleware.SetErrorCode(r.Context(), errcode.Forbidden)
	hdr := w.Header()
	hdr.Set("Content-Type", "text/plain; charset=utf-8")
	hdr.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	hdr.Set("X-Frame-Options", "DENY")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Robots-Tag", "noindex")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusForbidden)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, body)
	}
}

func (h *handler) internalError(w http.ResponseWriter, r *http.Request, err error) {
	if !errors.Is(err, context.Canceled) {
		h.log.ErrorContext(r.Context(), "site: serve", "host", r.Host, "path", r.URL.Path, "err", err)
	}
	h.writeError(w, r, http.StatusInternalServerError)
}

// The values every response carries are shared and assigned, where Header.Set
// would allocate each one per request. Nothing may write into them: Set
// replaces the slice and Add copies one that is full, as these are.
var (
	valNosniff     = []string{"nosniff"}
	valReferrer    = []string{"strict-origin-when-cross-origin"}
	valCacheGated  = []string{cacheGated}
	valCacheLatest = []string{cacheLatest}
	valNoindex     = []string{"noindex"}
)

func (h *handler) setCommonHeaders(w http.ResponseWriter, p *artifact.Published, pinned bool) {
	hdr := w.Header()
	hdr["X-Content-Type-Options"] = valNosniff
	hdr["Referrer-Policy"] = valReferrer
	if csp := h.csp(p); csp != "" {
		if csp == h.opts.DefaultCSP {
			hdr["Content-Security-Policy"] = h.defaultCSP
		} else {
			hdr.Set("Content-Security-Policy", csp)
		}
	}
	gated := p != nil && p.Gated()
	switch {
	case gated:
		hdr["Cache-Control"] = valCacheGated
	case pinned:
		hdr["Cache-Control"] = h.valImmutable
	default:
		hdr["Cache-Control"] = valCacheLatest
	}
}

func (h *handler) setErrorHeaders(w http.ResponseWriter, p *artifact.Published) {
	h.setCommonHeaders(w, p, false)
	w.Header().Set("X-Robots-Tag", "noindex")
}

// setPageHeaders' page is an HTML page: where every load must reach the handler,
// the version's own Cache-Control may not let a cache keep it.
func (h *handler) setPageHeaders(hdr http.Header, r *http.Request, p *artifact.Published, pinned, page bool, own []headers.Header) {
	if !p.Indexable {
		hdr["X-Robots-Tag"] = valNoindex
	}
	// A staged version is a preview: no public address stands for it yet.
	if pinned && !p.Staged && h.opts.URL != nil {
		hdr.Set("Link", canonicalLink(h.opts.URL(p.Slug), r.URL.Path))
	}
	revalidate := page && !p.Gated() && h.revalidates()
	if revalidate {
		hdr["Cache-Control"] = valCacheLatest
	}
	h.setOwnHeaders(hdr, p, own)
	if revalidate {
		hdr.Set("Cache-Control", headers.Revalidate(hdr.Get("Cache-Control")))
	}
}

// canonicalLink is the Link field that names urlPath, as cleanPath reads it,
// under root (ending in "/").
func canonicalLink(root, urlPath string) string {
	clean, dir, _ := cleanPath(urlPath)
	if dir && clean != "" {
		clean += "/"
	}
	return "<" + root + strings.TrimPrefix((&url.URL{Path: "/" + clean}).EscapedPath(), "/") + `>; rel="canonical"`
}

func (h *handler) csp(p *artifact.Published) string {
	policy := h.opts.DefaultCSP
	if p == nil {
		return policy
	}
	if p.CSP != "" && h.opts.AllowCSPOverride {
		policy = csp.Merge(policy, p.CSP)
	}
	// A gated page stays out of other sites' frames: the browser sends no
	// sign-in to a frame there, and what would show is the way in.
	if p.FrameAncestors != "" && h.opts.AllowEmbedding && !p.Gated() {
		policy = csp.AddFrameAncestors(policy, p.FrameAncestors)
	}
	return policy
}

// reviewCSP is the policy of a page with the comment layer, served on host: the
// artifact's plus the layer's two files and endpoints by address, so the switch
// loads the layer and nothing else of the origin. Without the host's public
// address it is the artifact's.
func (h *handler) reviewCSP(p *artifact.Published, host string) string {
	policy := h.csp(p)
	if policy == "" || h.opts.URL == nil {
		return policy
	}
	origin := strings.TrimSuffix(h.opts.URL(host), "/")
	return csp.AddSources(policy,
		csp.Source{Directive: "script-src", Source: origin + ReviewScriptPath},
		csp.Source{Directive: "style-src", Source: origin + ReviewStylePath},
		csp.Source{Directive: "connect-src", Source: origin + ReviewPrefix})
}

func contentType(ct string) string {
	if ct == "" {
		return "application/octet-stream"
	}
	lower := strings.ToLower(ct)
	if strings.Contains(lower, "charset=") {
		return ct
	}
	base, _, _ := strings.Cut(lower, ";")
	base = strings.TrimSpace(base)
	if strings.HasPrefix(base, "text/") || base == "application/javascript" || base == "application/json" {
		return ct + "; charset=utf-8"
	}
	return ct
}
