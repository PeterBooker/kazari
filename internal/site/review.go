package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/cookie"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/present"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/views"
)

// Reviews is what a page under review asks of the comments on its artifact.
// review.Service implements it.
type Reviews interface {
	Standing(ctx context.Context, actor review.Actor, slug string) (review.Standing, error)
	List(ctx context.Context, actor review.Actor, q review.Query) (review.Page, error)
	Open(ctx context.Context, actor review.Actor, req review.OpenRequest) (*review.Thread, error)
	Reply(ctx context.Context, actor review.Actor, req review.ReplyRequest) (*review.Thread, error)
	Resolve(ctx context.Context, actor review.Actor, req review.ResolveRequest) ([]review.Thread, error)
	EditComment(ctx context.Context, actor review.Actor, slug string, id int64, body string) (*review.Thread, error)
	DeleteComment(ctx context.Context, actor review.Actor, slug string, id int64) (*review.Thread, error)
	NewGuest(ctx context.Context, slug, prefix, name string) (*review.Guest, string, error)
	Guest(ctx context.Context, slug, token string) (*review.Guest, error)
	MarkSeen(ctx context.Context, actor review.Actor, slug string) error
	MaxBody() int
}

// The paths of a page under review that are the layer's own: its two
// files, and under ReviewPrefix what it reads and writes, as JSON, and
// where it sends a member to sign in.
const (
	ReviewPrefix = ReservedPrefix + "review/"

	reviewSignInRoute   = ReviewPrefix + "signin"
	reviewMeRoute       = ReviewPrefix + "me"
	reviewGuestRoute    = ReviewPrefix + "guest"
	reviewThreadsRoute  = ReviewPrefix + "threads"
	reviewRepliesRoute  = ReviewPrefix + "threads/{number}/comments"
	reviewResolveRoute  = ReviewPrefix + "threads/{number}/resolve"
	reviewReopenRoute   = ReviewPrefix + "threads/{number}/reopen"
	reviewCommentsRoute = ReviewPrefix + "comments/{id}"
)

// ReviewWritesPerMinute is how much one address may write to the comments
// in a minute.
const ReviewWritesPerMinute = 20

const (
	// guestCookie remembers the name a guest typed, before the __Host-
	// prefix. It is HttpOnly, so the page's own script cannot read it, and
	// on a page that needs a share link it is worth nothing without the
	// link's view cookie beside it.
	guestCookie = "kazari_guest"
	// guestCookieTTL is as long as a browser keeps a cookie; a share link
	// ends its guest's right to write long before.
	guestCookieTTL = 400 * 24 * time.Hour
	// maxReviewBody bounds a request's JSON: a comment and its anchor.
	maxReviewBody = 64 << 10
	// reviewPage is how many threads one request for them returns at most,
	// and reviewPageBytes how many bytes of comments: the page ends with
	// the thread that reaches it. reviewChunk is how many threads are read
	// from the comments at a time.
	reviewPage      = review.MaxListLimit
	reviewPageBytes = 1 << 20
	reviewChunk     = 10
)

//go:embed review/review.js review/review.css
var reviewFS embed.FS

// reviewAsset is a file of the comment layer with its validator.
type reviewAsset struct {
	body        []byte
	contentType string
	etag        string
}

var reviewAssets = func() map[string]reviewAsset {
	out := map[string]reviewAsset{}
	for path, f := range map[string]struct{ name, contentType string }{
		ReviewScriptPath: {"review/review.js", "text/javascript; charset=utf-8"},
		ReviewStylePath:  {"review/review.css", "text/css; charset=utf-8"},
	} {
		body, err := reviewFS.ReadFile(f.name)
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(body)
		out[path] = reviewAsset{body: body, contentType: f.contentType, etag: `"` + hex.EncodeToString(sum[:12]) + `"`}
	}
	return out
}()

// isReviewPath reports whether a reserved path is the comment layer's and
// not the gate's.
func isReviewPath(path string) bool {
	_, asset := reviewAssets[path]
	return asset || strings.HasPrefix(path, ReviewPrefix)
}

// serveReview answers the comment layer's paths for artifact p, which has
// review on, on host. Who may open the page may comment on it: a member, a
// guest of a share link that carries the right, and on a page that asks
// for neither, anyone.
func (h *handler) serveReview(w http.ResponseWriter, r *http.Request, p *artifact.Published, host string) {
	// The answers below say who is reading, and the reader's cookie rides
	// along when a sibling artifact's page asks for them: same-origin stops
	// the browser handing them over, on a page that needs no sign-in too.
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if a, ok := reviewAssets[r.URL.Path]; ok {
		h.serveReviewAsset(w, r, a)
		return
	}
	rc := &reviewCall{h: h, w: w, r: r, p: p}
	if r.URL.Path == reviewSignInRoute {
		rc.signIn(host)
		return
	}
	access, err := h.opts.Gate.Viewer(r, p, host)
	if err != nil {
		rc.fail(err)
		return
	}
	// A browser sends no bearer token of its own accord, so a request with
	// one is a tool's, whatever the gate made of the token: a tool reads
	// and answers comments through the API, under its user's name.
	auth := r.Header.Get("Authorization")
	if scheme, _, _ := strings.Cut(auth, " "); strings.EqualFold(scheme, "Bearer") {
		access = views.Access{Via: views.ViaKey}
	}
	switch {
	case access.Via == views.ViaKey:
		rc.refuse(http.StatusUnauthorized, errcode.Unauthorized, "comments are written in a browser; a key reads and answers them through the API")
		return
	case access.Via == views.ViaMember, access.Via == views.ViaShareLink && access.MayComment:
	case !p.Gated():
		access = views.Access{Via: views.ViaPublic}
	default:
		rc.refuse(http.StatusUnauthorized, errcode.Unauthorized, "sign in to comment on this page, or open it with a link made for comments")
		return
	}
	if err := rc.identify(access); err != nil {
		rc.fail(err)
		return
	}
	rc.route(strings.Split(strings.TrimPrefix(r.URL.Path, ReviewPrefix), "/"))
}

func (h *handler) serveReviewAsset(w http.ResponseWriter, r *http.Request, a reviewAsset) {
	middleware.SetRoute(r.Context(), r.URL.Path)
	hdr := w.Header()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		hdr.Set("Allow", "GET, HEAD")
		h.writeError(w, r, http.StatusMethodNotAllowed)
		return
	}
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Robots-Tag", "noindex")
	// The file changes with the server, never with the artifact, so every
	// load asks whether it still holds.
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("ETag", a.etag)
	if inm := r.Header.Values("If-None-Match"); len(inm) > 0 && noneMatch(inm, a.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	hdr.Set("Content-Type", a.contentType)
	hdr.Set("Content-Length", strconv.Itoa(len(a.body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(a.body)
	}
}

// reviewCall is one request for the comments of p by actor.
type reviewCall struct {
	h     *handler
	w     http.ResponseWriter
	r     *http.Request
	p     *artifact.Published
	actor review.Actor
	// link is the prefix of the share link a guest came through.
	link string
	// st is the actor's standing once standing has read it, and readOnly
	// whether this host's version is only read.
	st       *review.Standing
	readOnly bool
}

// standing returns the actor's standing on the artifact as this host gives
// it. A version that is neither published, the latest nor staged is there
// to be read: its host takes no writes, and nobody moderates through it.
func (c *reviewCall) standing() (review.Standing, error) {
	if c.st == nil {
		st, err := c.h.opts.Reviews.Standing(c.r.Context(), c.actor, c.p.Slug)
		if err != nil {
			return review.Standing{}, err
		}
		c.readOnly = !c.p.Staged && c.p.VersionNumber != st.PublishedVersion && c.p.VersionNumber != st.LatestVersion
		if c.readOnly {
			st.Moderator = false
		}
		c.st = &st
	}
	return *c.st, nil
}

// identify sets who is asking: the member the gate named, or a guest, of
// the share link it named or of none, under the name this browser typed,
// if it has.
func (c *reviewCall) identify(access views.Access) error {
	ctx := c.r.Context()
	if access.Via == views.ViaMember {
		if access.NoReview {
			return review.Errorf(review.ErrForbidden, "this sign-in was made with an API key that does not hold artifacts:review")
		}
		admin := false
		if c.h.opts.Admin != nil {
			var err error
			if admin, err = c.h.opts.Admin(ctx, access.Handle); err != nil {
				return err
			}
		}
		c.actor = review.Actor{Handle: access.Handle, Admin: admin, Kind: review.AuthorMember, Browser: true}
		return nil
	}
	c.link = access.Link
	guest := &review.Guest{LinkPrefix: access.Link, Link: access.LinkLabel}
	if token := c.h.cookies().Get(c.r, guestCookie); token != "" {
		named, err := c.h.opts.Reviews.Guest(ctx, c.p.Slug, token)
		switch {
		case errors.Is(err, review.ErrGuestNotFound):
		case err != nil:
			return err
		// A name typed on one link does not write through another, nor
		// without one.
		case named.LinkPrefix == access.Link:
			guest = named
		}
	}
	c.actor = review.Actor{Kind: review.AuthorGuest, Guest: guest, Browser: true, Shown: c.p.VersionNumber}
	return nil
}

func (h *handler) cookies() cookie.Host { return cookie.Host{Insecure: h.opts.InsecureCookies} }

func (h *handler) now() time.Time {
	if h.opts.Now != nil {
		return h.opts.Now()
	}
	return time.Now()
}

// signIn sends a visitor of a page anyone may open to sign in, and back to
// the path they were on: a member is a guest there until they have. A page
// that asks for a sign-in has had it.
func (c *reviewCall) signIn(host string) {
	middleware.SetRoute(c.r.Context(), reviewSignInRoute)
	if c.r.Method != http.MethodGet {
		c.w.Header().Set("Allow", "GET")
		c.refuse(http.StatusMethodNotAllowed, errcode.MethodNotAllowed, "this address takes GET")
		return
	}
	if c.p.Gated() {
		c.refuse(http.StatusNotFound, errcode.NotFound, "there is nothing at this address")
		return
	}
	c.h.opts.Gate.SignIn(c.w, c.r, host, c.r.URL.Query().Get("path"))
}

// route answers the path under ReviewPrefix that parts spells.
func (c *reviewCall) route(parts []string) {
	get, post := c.r.Method == http.MethodGet, c.r.Method == http.MethodPost
	switch {
	case len(parts) == 1 && parts[0] == "me":
		c.handle(reviewMeRoute, get, "GET", c.me)
	case len(parts) == 1 && parts[0] == "guest":
		c.handle(reviewGuestRoute, post, "POST", c.name)
	case len(parts) == 1 && parts[0] == "threads":
		if get {
			c.handle(reviewThreadsRoute, true, "", c.threads)
			return
		}
		c.handle(reviewThreadsRoute, post, "GET, POST", c.open)
	case len(parts) == 3 && parts[0] == "threads" && parts[2] == "comments":
		c.handle(reviewRepliesRoute, post, "POST", func() error { return c.onThread(parts[1], c.reply) })
	case len(parts) == 3 && parts[0] == "threads" && parts[2] == "resolve":
		c.handle(reviewResolveRoute, post, "POST", func() error { return c.onThread(parts[1], c.resolve(false)) })
	case len(parts) == 3 && parts[0] == "threads" && parts[2] == "reopen":
		c.handle(reviewReopenRoute, post, "POST", func() error { return c.onThread(parts[1], c.resolve(true)) })
	case len(parts) == 2 && parts[0] == "comments":
		switch c.r.Method {
		case http.MethodPatch:
			c.handle(reviewCommentsRoute, true, "", func() error { return c.onComment(parts[1], c.edit) })
		default:
			c.handle(reviewCommentsRoute, c.r.Method == http.MethodDelete, "PATCH, DELETE", func() error { return c.onComment(parts[1], c.remove) })
		}
	default:
		c.refuse(http.StatusNotFound, errcode.NotFound, "there is nothing at this address")
	}
}

// handle runs fn for a request whose method the route takes, after the
// checks every write passes, and answers the error fn returns.
func (c *reviewCall) handle(route string, allowed bool, allow string, fn func() error) {
	middleware.SetRoute(c.r.Context(), route)
	if !allowed {
		c.w.Header().Set("Allow", allow)
		c.refuse(http.StatusMethodNotAllowed, errcode.MethodNotAllowed, "this address takes "+allow)
		return
	}
	if c.r.Method != http.MethodGet {
		if _, err := c.standing(); err != nil {
			c.fail(err)
			return
		}
		if c.readOnly {
			c.refuse(http.StatusForbidden, errcode.Forbidden, "this version is only read; comment on the published or latest version")
			return
		}
		if !c.writable() {
			return
		}
	}
	if err := fn(); err != nil {
		c.fail(err)
	}
}

// writable passes a write that the page on this very host sent, as JSON,
// within what its address may write in a minute. A form on another site
// can send neither the Origin nor the content type.
func (c *reviewCall) writable() bool {
	origin, err := url.Parse(c.r.Header.Get("Origin"))
	if err != nil || origin.Host == "" || !strings.EqualFold(origin.Host, c.r.Host) {
		c.refuse(http.StatusForbidden, errcode.Forbidden, "this request was not sent from this page")
		return false
	}
	if ct, _, _ := strings.Cut(c.r.Header.Get("Content-Type"), ";"); !strings.EqualFold(strings.TrimSpace(ct), "application/json") {
		c.refuse(http.StatusUnsupportedMediaType, errcode.InvalidArgument, "Content-Type must be application/json")
		return false
	}
	if wait := c.h.opts.ReviewWrites.Reserve(c.r.Context(), ratelimit.IPKey(c.r)); wait > 0 {
		c.w.Header().Set("Retry-After", ratelimit.RetryAfter(wait))
		c.refuse(http.StatusTooManyRequests, errcode.RateLimited, "too many comments from this address; try again in "+ratelimit.WaitText(wait))
		return false
	}
	return true
}

// decode reads the request's JSON into v.
func (c *reviewCall) decode(v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(c.w, c.r.Body, maxReviewBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			return err
		}
		return review.Errorf(review.ErrInvalid, "the request is not the JSON this address takes")
	}
	return nil
}

func (c *reviewCall) onThread(number string, fn func(number int) error) error {
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 {
		return review.ErrThreadNotFound
	}
	return fn(n)
}

func (c *reviewCall) onComment(id string, fn func(id int64) error) error {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 1 {
		return review.ErrCommentNotFound
	}
	return fn(n)
}

// reviewMe is what the layer learns of the page and of its reader.
type reviewMe struct {
	Slug string `json:"slug"`
	// Version is the version this host shows; Staged says it is not
	// published yet, and ReadOnly that it is only read.
	Version          int  `json:"version"`
	Staged           bool `json:"staged"`
	ReadOnly         bool `json:"read_only"`
	PublishedVersion int  `json:"published_version"`
	LatestVersion    int  `json:"latest_version"`
	// Published and VersionURL are the addresses of the published version
	// and of a version, with {n} for its number.
	Published  string `json:"published"`
	VersionURL string `json:"version_url"`
	// SignIn is where a guest who is a member signs in, on a page that
	// asks nobody to; "" for everyone else.
	SignIn string `json:"sign_in,omitempty"`
	// Theme is the layer's: artifact.ReviewThemeDark unless the artifact's
	// metadata asks for the light one.
	Theme  string       `json:"theme"`
	Viewer reviewViewer `json:"viewer"`
	Limits reviewLimits `json:"limits"`
}

// reviewViewer is who is reading. A guest without a name yet has Name "",
// and types one before the first comment.
type reviewViewer struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Handle    string `json:"handle,omitempty"`
	Link      string `json:"link,omitempty"`
	Moderator bool   `json:"moderator"`
}

type reviewLimits struct {
	Body        int `json:"body"`
	Name        int `json:"name"`
	Quote       int `json:"quote"`
	ElementText int `json:"element_text"`
	Context     int `json:"context"`
}

func (c *reviewCall) me() error {
	st, err := c.standing()
	if err != nil {
		return err
	}
	me := reviewMe{
		Slug: c.p.Slug, Version: c.p.VersionNumber, Staged: c.p.Staged, ReadOnly: c.readOnly,
		PublishedVersion: st.PublishedVersion, LatestVersion: st.LatestVersion,
		Theme:  artifact.ReviewThemeDark,
		Viewer: reviewViewer{Kind: c.actor.Kind, Name: c.actor.Handle, Handle: c.actor.Handle, Moderator: st.Moderator},
		Limits: reviewLimits{Body: c.h.opts.Reviews.MaxBody(), Name: review.MaxGuestName, Quote: review.MaxQuote,
			ElementText: review.MaxElementText, Context: review.QuoteContext},
	}
	if c.p.Metadata[artifact.MetaReviewTheme] == artifact.ReviewThemeLight {
		me.Theme = artifact.ReviewThemeLight
	}
	if g := c.actor.Guest; g != nil {
		me.Viewer.Name, me.Viewer.Link = g.Name, g.Link
	}
	if c.actor.Kind == review.AuthorGuest && !c.p.Gated() {
		me.SignIn = reviewSignInRoute
	}
	if c.h.opts.URL != nil {
		me.Published = c.h.opts.URL(c.p.Slug)
		me.VersionURL = c.h.opts.URL(c.p.Slug + artifact.VersionSeparator + "{n}")
	}
	c.json(http.StatusOK, me)
	return nil
}

// name gives a guest the name they typed, and their browser the cookie
// that finds it again. A reader who has a name keeps it.
func (c *reviewCall) name() error {
	var req struct {
		Name string `json:"name"`
	}
	if err := c.decode(&req); err != nil {
		return err
	}
	if c.actor.Kind != review.AuthorGuest {
		return review.Errorf(review.ErrInvalid, "you are signed in, and comment under your own name")
	}
	if c.actor.Guest.ID == 0 {
		g, token, err := c.h.opts.Reviews.NewGuest(c.r.Context(), c.p.Slug, c.link, req.Name)
		if err != nil {
			return err
		}
		c.actor.Guest = g
		c.h.cookies().Set(c.w, guestCookie, token, guestCookieTTL)
	}
	return c.me()
}

// reviewThread is a thread as the layer shows it, with what this reader may
// do to it.
type reviewThread struct {
	Number     int              `json:"number"`
	Status     string           `json:"status"`
	Version    int              `json:"version"`
	Path       string           `json:"path"`
	Anchor     review.Anchor    `json:"anchor"`
	Placement  *reviewPlacement `json:"placement,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
	ResolvedAt *time.Time       `json:"resolved_at,omitempty"`
	ResolvedIn int              `json:"resolved_in,omitempty"`
	MayResolve bool             `json:"may_resolve"`
	Comments   []reviewComment  `json:"comments"`
}

type reviewPlacement struct {
	Version int           `json:"version"`
	State   string        `json:"state"`
	Anchor  review.Anchor `json:"anchor"`
}

type reviewComment struct {
	ID        int64        `json:"id"`
	Kind      string       `json:"kind"`
	Author    reviewAuthor `json:"author"`
	Body      string       `json:"body,omitempty"`
	CreatedAt time.Time    `json:"created_at"`
	Edited    bool         `json:"edited,omitempty"`
	Deleted   bool         `json:"deleted,omitempty"`
	MayEdit   bool         `json:"may_edit,omitempty"`
	MayDelete bool         `json:"may_delete,omitempty"`
}

type reviewAuthor struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Handle string `json:"handle,omitempty"`
	Link   string `json:"link,omitempty"`
	// Mine marks what this reader wrote.
	Mine bool `json:"mine,omitempty"`
}

func (c *reviewCall) thread(t *review.Thread, moderator bool) reviewThread {
	now := c.h.now()
	out := reviewThread{Number: t.Number, Status: t.Status(), Version: t.Version, Path: t.Path, Anchor: t.Anchor,
		CreatedAt: t.CreatedAt, ResolvedAt: t.ResolvedAt, ResolvedIn: t.ResolvedIn, MayResolve: !c.readOnly && c.actor.MayResolve(t),
		Comments: make([]reviewComment, 0, len(t.Comments))}
	if p := t.Placement; p != nil {
		out.Placement = &reviewPlacement{Version: p.Version, State: p.State, Anchor: p.Anchor}
	}
	for i := range t.Comments {
		cm := &t.Comments[i]
		mayEdit := !c.readOnly && c.actor.MayEdit(cm, now)
		out.Comments = append(out.Comments, reviewComment{
			ID: cm.ID, Kind: cm.Kind, Body: cm.Body, CreatedAt: cm.CreatedAt, Edited: cm.EditedAt != nil, Deleted: cm.DeletedAt != nil,
			Author: reviewAuthor{Kind: cm.Author.Kind, Name: cm.Author.Name, Handle: cm.Author.Handle, Link: cm.Author.Link,
				Mine: mine(c.actor, cm)},
			MayEdit:   mayEdit,
			MayDelete: mayEdit || (moderator && cm.Kind == review.KindComment && cm.DeletedAt == nil),
		})
	}
	return out
}

// mine reports whether the actor wrote cm, as a person: what an agent
// wrote with their credential is the agent's.
func mine(actor review.Actor, cm *review.Comment) bool {
	if actor.Kind != cm.Author.Kind {
		return false
	}
	if actor.Kind == review.AuthorGuest {
		return actor.Guest.ID != 0 && actor.Guest.ID == cm.Author.GuestID
	}
	return actor.Handle == cm.Author.Handle
}

// one answers with a thread a write changed.
func (c *reviewCall) one(status int, t *review.Thread) error {
	st, err := c.standing()
	if err != nil {
		return err
	}
	c.json(status, c.thread(t, st.Moderator))
	return nil
}

// threads answers with one page of every thread of the artifact, open and
// resolved, each as the version this host shows left it; a version that is
// only read lists the threads written up to it. A page holds up to
// reviewPage threads, read reviewChunk at a time, and ends after the thread
// that takes its comments past reviewPageBytes. The reader has seen the
// comments once the page itself has asked for the last page of them.
func (c *reviewCall) threads() error {
	ctx := c.r.Context()
	st, err := c.standing()
	if err != nil {
		return err
	}
	out := struct {
		Threads []reviewThread `json:"threads"`
		Next    string         `json:"next,omitempty"`
	}{Threads: []reviewThread{}}
	cursor, read, budget := c.r.URL.Query().Get("cursor"), 0, reviewPageBytes
	for {
		page, err := c.h.opts.Reviews.List(ctx, c.actor, review.Query{Slug: c.p.Slug, Status: review.StatusAll, At: c.p.VersionNumber,
			Full: true, Cursor: cursor, Limit: min(reviewChunk, reviewPage-read)})
		if err != nil {
			return err
		}
		cursor = page.NextCursor
		for i := range page.Threads {
			t := &page.Threads[i]
			read++
			if c.readOnly && t.Version > c.p.VersionNumber {
				continue
			}
			for j := range t.Comments {
				budget -= len(t.Comments[j].Body)
			}
			out.Threads = append(out.Threads, c.thread(t, st.Moderator))
			if budget <= 0 && i < len(page.Threads)-1 {
				cursor = strconv.Itoa(t.Number)
				break
			}
		}
		if cursor == "" || budget <= 0 || read >= reviewPage || len(page.Threads) == 0 {
			break
		}
	}
	out.Next = cursor
	if out.Next == "" && c.r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		if err := c.h.opts.Reviews.MarkSeen(ctx, c.actor, c.p.Slug); err != nil {
			return err
		}
	}
	c.json(http.StatusOK, out)
	return nil
}

func (c *reviewCall) open() error {
	var req struct {
		// File is the stored file behind the page, as the review script's
		// tag names it.
		File   string        `json:"file"`
		Anchor review.Anchor `json:"anchor"`
		Body   string        `json:"body"`
	}
	if err := c.decode(&req); err != nil {
		return err
	}
	t, err := c.h.opts.Reviews.Open(c.r.Context(), c.actor, review.OpenRequest{Slug: c.p.Slug, Version: c.p.VersionNumber,
		Path: req.File, Anchor: &req.Anchor, Body: req.Body})
	if err != nil {
		return err
	}
	return c.one(http.StatusCreated, t)
}

func (c *reviewCall) reply(number int) error {
	var req struct {
		Body string `json:"body"`
	}
	if err := c.decode(&req); err != nil {
		return err
	}
	t, err := c.h.opts.Reviews.Reply(c.r.Context(), c.actor, review.ReplyRequest{Slug: c.p.Slug, Thread: number, Body: req.Body})
	if err != nil {
		return err
	}
	return c.one(http.StatusCreated, t)
}

// resolve resolves a thread in the version this host shows, or reopens it.
func (c *reviewCall) resolve(reopen bool) func(number int) error {
	return func(number int) error {
		var req struct{}
		if err := c.decode(&req); err != nil {
			return err
		}
		ts, err := c.h.opts.Reviews.Resolve(c.r.Context(), c.actor, review.ResolveRequest{Slug: c.p.Slug, Threads: []int{number},
			Reopen: reopen, Version: c.p.VersionNumber})
		if err != nil {
			return err
		}
		return c.one(http.StatusOK, &ts[0])
	}
}

func (c *reviewCall) edit(id int64) error {
	var req struct {
		Body string `json:"body"`
	}
	if err := c.decode(&req); err != nil {
		return err
	}
	t, err := c.h.opts.Reviews.EditComment(c.r.Context(), c.actor, c.p.Slug, id, req.Body)
	if err != nil {
		return err
	}
	return c.one(http.StatusOK, t)
}

func (c *reviewCall) remove(id int64) error {
	t, err := c.h.opts.Reviews.DeleteComment(c.r.Context(), c.actor, c.p.Slug, id)
	if err != nil {
		return err
	}
	return c.one(http.StatusOK, t)
}

// json writes v. Nothing here is for a cache or another origin to keep,
// and nothing is read as HTML, so its characters are sent as they are.
func (c *reviewCall) json(status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		c.fail(err)
		return
	}
	body := buf.Bytes()
	hdr := c.w.Header()
	hdr.Set("Content-Type", "application/json; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Robots-Tag", "noindex")
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	c.w.WriteHeader(status)
	if c.r.Method != http.MethodHead {
		_, _ = c.w.Write(body)
	}
}

// refuse answers with an error in the shape of the API's.
func (c *reviewCall) refuse(status int, code, message string) {
	middleware.SetErrorCode(c.r.Context(), code)
	c.json(status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// fail answers the error of a call to the review service, as the API
// would, and logs one that is the server's own.
func (c *reviewCall) fail(err error) {
	status, body := present.Error(err)
	if status >= http.StatusInternalServerError {
		c.h.log.ErrorContext(c.r.Context(), "site: review", "slug", c.p.Slug, "path", c.r.URL.Path, "err", err)
	}
	c.refuse(status, body.Code, body.Message)
}
