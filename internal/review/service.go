package review

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math"
	"mime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/db"
)

// Limits a Service applies when its Options name none.
const (
	DefaultMaxOpenThreads      = 500
	DefaultMaxComments         = 100
	DefaultMaxBody             = 4096
	DefaultGuestCommentsPerDay = 200
	DefaultClaimTTL            = 30 * time.Minute
)

// maxTextBytes is the largest file whose text a quote is looked for in.
const maxTextBytes = 4 << 20

// Artifacts is what the service asks of the artifact service: whether an
// actor may read an artifact, and the content of its files.
type Artifacts interface {
	Get(ctx context.Context, actor artifact.Actor, slug string) (*artifact.Artifact, []artifact.Version, error)
	OpenFile(ctx context.Context, actor artifact.Actor, slug, path string, version int) (artifact.File, io.ReadSeekCloser, error)
}

// Options configure a Service. A zero limit is its default.
type Options struct {
	// Disabled turns review off: every method answers ErrDisabled.
	Disabled bool
	// MaxOpenThreads is per artifact; resolved threads do not count.
	MaxOpenThreads int
	// MaxComments is per thread.
	MaxComments int
	// MaxBody is the bytes of one comment.
	MaxBody int
	// GuestCommentsPerDay is per share link.
	GuestCommentsPerDay int
	// ClaimTTL is how long a claim lasts.
	ClaimTTL time.Duration

	// Render returns the page a file that is no HTML is served as, such as
	// a Markdown file's, and false for a file served as stored. Nil
	// renders none: the words of such a page are then never looked for.
	Render func(name string, src []byte) ([]byte, bool)

	Now    func() time.Time // default time.Now
	Logger *slog.Logger     // audit failures; default slog.Default()
}

func (o Options) withDefaults() Options {
	if o.MaxOpenThreads <= 0 {
		o.MaxOpenThreads = DefaultMaxOpenThreads
	}
	if o.MaxComments <= 0 {
		o.MaxComments = DefaultMaxComments
	}
	if o.MaxBody <= 0 {
		o.MaxBody = DefaultMaxBody
	}
	if o.GuestCommentsPerDay <= 0 {
		o.GuestCommentsPerDay = DefaultGuestCommentsPerDay
	}
	if o.ClaimTTL <= 0 {
		o.ClaimTTL = DefaultClaimTTL
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return o
}

// Service holds the rules of review: who may read and write a thread, the
// limits, the claims and the audit trail. It is safe for concurrent use;
// the store resolves races.
type Service struct {
	store *store
	arts  Artifacts
	rec   audit.Recorder
	opts  Options
}

// New returns a Service over store for the artifacts of arts; a nil rec
// discards audit events.
func New(d *db.DB, arts Artifacts, rec audit.Recorder, opts Options) *Service {
	if rec == nil {
		rec = audit.Nop{}
	}
	return &Service{store: &store{db: d}, arts: arts, rec: rec, opts: opts.withDefaults()}
}

// MaxBody is the bytes one comment may hold.
func (s *Service) MaxBody() int { return s.opts.MaxBody }

// Enabled reports whether review is on.
func (s *Service) Enabled() bool { return !s.opts.Disabled }

func (s *Service) now() time.Time { return s.opts.Now().UTC() }

// access returns the artifact when the actor may read its threads: a user
// who may read the artifact, or a guest, whom the page's gate let in and
// who reads what anyone may. An agent is a user's credential.
func (s *Service) access(ctx context.Context, actor Actor, slug string) (*artifact.Artifact, []artifact.Version, error) {
	if s.opts.Disabled {
		return nil, nil, ErrDisabled
	}
	switch actor.Kind {
	case AuthorGuest:
		if actor.Guest == nil || actor.Handle != "" {
			return nil, nil, Errorf(ErrForbidden, "a guest comments on the page, in a browser")
		}
	case AuthorMember, AuthorAgent:
		if actor.Handle == "" {
			return nil, nil, Errorf(ErrForbidden, "an authenticated actor is required")
		}
	default:
		return nil, nil, Errorf(ErrForbidden, "an authenticated actor is required")
	}
	return s.arts.Get(ctx, actor.Actor, slug)
}

// named refuses a guest who has typed no name yet: they read, and write
// once NewGuest has named them.
func named(actor Actor) error {
	if actor.Kind == AuthorGuest && actor.Guest.ID == 0 {
		return Errorf(ErrForbidden, "type your name before commenting")
	}
	return nil
}

func (s *Service) record(ctx context.Context, actor Actor, action, slug string, number int, details map[string]string) {
	if details == nil {
		details = map[string]string{}
	}
	details["thread"] = strconv.Itoa(number)
	// A guest has no handle, and no word here could not be one: the event
	// names the share link instead, or says a guest who came by none.
	by := actor.Handle
	if actor.Kind == AuthorGuest {
		details["author"] = AuthorGuest
		if actor.Guest.LinkPrefix != "" {
			details["link"] = actor.Guest.LinkPrefix
		}
	}
	if actor.Kind == AuthorAgent {
		details["author"] = AuthorAgent
	}
	if actor.Credential != "" {
		details["credential"] = actor.Credential
	}
	e := audit.Event{At: s.now(), Actor: by, Action: action, Slug: slug, Details: details}
	if err := s.rec.Record(ctx, e); err != nil {
		s.opts.Logger.ErrorContext(ctx, "audit record failed", "action", action, "slug", slug, "err", err)
	}
}

// List returns one page of an artifact's threads.
func (s *Service) List(ctx context.Context, actor Actor, q Query) (Page, error) {
	_, versions, err := s.access(ctx, actor, q.Slug)
	if err != nil {
		return Page{}, err
	}
	q.Hide = hidden(actor, versions)
	switch q.Status {
	case "":
		q.Status = StatusOpen
	case StatusOpen, StatusResolved, StatusAll:
	default:
		return Page{}, Errorf(ErrInvalid, "status must be open, resolved or all")
	}
	if q.Version < 0 || q.At < 0 || q.Limit < 0 {
		return Page{}, Errorf(ErrInvalid, "version and limit are not negative")
	}
	if q.Path != "" {
		clean, err := artifact.ValidatePath(q.Path)
		if err != nil {
			return Page{}, err
		}
		q.Path = clean
	}
	q.Limit = min(q.Limit, MaxListLimit)
	if q.Limit == 0 {
		q.Limit = DefaultListLimit
	}
	return s.store.Threads(ctx, q)
}

// Inbox returns one page of the open threads on the artifacts the actor
// owns, created or updated, newest activity first.
func (s *Service) Inbox(ctx context.Context, actor Actor, cursor string, limit int) (Page, error) {
	if s.opts.Disabled {
		return Page{}, ErrDisabled
	}
	if actor.Kind == AuthorGuest || actor.Handle == "" {
		return Page{}, Errorf(ErrForbidden, "an authenticated actor is required")
	}
	if limit < 0 {
		return Page{}, Errorf(ErrInvalid, "limit is not negative")
	}
	return s.store.Inbox(ctx, actor.Handle, actor.Slugs, cursor, limit)
}

// EventsRequest asks what happened after a cursor.
type EventsRequest struct {
	// Slug keeps one artifact's rows. Without it the actor hears of the
	// artifacts their inbox lists.
	Slug string
	// Kind is KindComment, KindResolve or KindReopen.
	Kind string
	// Cursor is the Cursor of an earlier answer; "" starts from now.
	Cursor string
	// MaxAge, unless zero, leaves out what is older.
	MaxAge time.Duration
	Limit  int // 0 = MaxEvents, which also caps it
}

// Events is what happened after a cursor, oldest first.
type Events struct {
	Rows []Activity
	// Cursor resumes after these rows.
	Cursor string
	// More says the next call has rows already.
	More bool
	// Skipped says MaxAge left rows out.
	Skipped bool
}

// Events returns the rows written after req.Cursor that the actor hears of:
// never the ones their own credential wrote, and without a cursor none, only
// where to resume from.
func (s *Service) Events(ctx context.Context, actor Actor, req EventsRequest) (Events, error) {
	if s.opts.Disabled {
		return Events{}, ErrDisabled
	}
	if actor.Kind == AuthorGuest || actor.Handle == "" {
		return Events{}, Errorf(ErrForbidden, "an authenticated actor is required")
	}
	switch req.Kind {
	case KindComment, KindResolve, KindReopen:
	default:
		return Events{}, Errorf(ErrInvalid, "kind must be comment, resolve or reopen")
	}
	if req.Limit < 0 || req.MaxAge < 0 {
		return Events{}, Errorf(ErrInvalid, "limit and max age are not negative")
	}
	if req.Slug != "" {
		if _, _, err := s.access(ctx, actor, req.Slug); err != nil {
			return Events{}, err
		}
	}
	q := ActivityQuery{Handle: actor.Handle, Slug: req.Slug, Kind: req.Kind, NotBy: actor.Credential, Slugs: actor.Slugs, Limit: MaxEvents}
	if req.Limit > 0 {
		q.Limit = min(req.Limit, MaxEvents)
	}
	if req.Cursor == "" {
		// Nothing is after the newest row, so this reads the head alone.
		q.After, q.Limit = math.MaxInt64, 1
		page, err := s.store.Activity(ctx, q)
		if err != nil {
			return Events{}, err
		}
		return Events{Cursor: strconv.FormatInt(page.Head, 10)}, nil
	}
	after, err := strconv.ParseInt(req.Cursor, 10, 64)
	if err != nil || after < 0 {
		return Events{}, Errorf(ErrInvalid, "invalid cursor")
	}
	q.After = after
	if req.MaxAge > 0 {
		q.Since = s.now().Add(-req.MaxAge)
	}
	page, err := s.store.Activity(ctx, q)
	if err != nil {
		return Events{}, err
	}
	out := Events{Rows: page.Rows, More: page.More, Skipped: page.Skipped}
	// A cursor from ahead of the newest row is put back at it.
	resume := page.Head
	if page.More {
		resume = page.Rows[len(page.Rows)-1].ID
	} else if n := len(page.Rows); n > 0 {
		resume = max(resume, page.Rows[n-1].ID)
	}
	out.Cursor = strconv.FormatInt(resume, 10)
	return out, nil
}

// InboxThread is a thread of the actor's inbox: Unread says it has a row the
// actor has not seen on the artifact's pages and did not write there.
type InboxThread struct {
	Thread
	Unread bool
}

// Unread marks each thread of an inbox page that has changed since the
// actor last saw its artifact's comments.
func (s *Service) Unread(ctx context.Context, actor Actor, threads []Thread) ([]InboxThread, error) {
	var slugs []string
	for _, t := range threads {
		if !slices.Contains(slugs, t.Slug) {
			slugs = append(slugs, t.Slug)
		}
	}
	unseen, err := s.store.Unseen(ctx, actor.Handle, slugs)
	if err != nil {
		return nil, err
	}
	out := make([]InboxThread, len(threads))
	for i, t := range threads {
		out[i] = InboxThread{Thread: t, Unread: slices.Contains(unseen[t.Slug], t.Number)}
	}
	return out, nil
}

// MarkSeen records that the actor, a member, has seen every comment the
// artifact has now, as its pages show them.
func (s *Service) MarkSeen(ctx context.Context, actor Actor, slug string) error {
	if s.opts.Disabled || actor.Kind != AuthorMember || actor.Handle == "" {
		return nil
	}
	return s.store.MarkSeen(ctx, actor.Handle, slug)
}

// Thread returns one thread with every comment.
func (s *Service) Thread(ctx context.Context, actor Actor, slug string, number int) (*Thread, error) {
	_, versions, err := s.access(ctx, actor, slug)
	if err != nil {
		return nil, err
	}
	t, err := s.store.Thread(ctx, slug, number)
	if err != nil {
		return nil, err
	}
	if err := visible(hidden(actor, versions), t); err != nil {
		return nil, err
	}
	return t, nil
}

// hidden returns the versions whose threads the actor does not read: for a
// guest, every staged version but the one their host shows.
func hidden(actor Actor, versions []artifact.Version) []int {
	if actor.Kind != AuthorGuest {
		return nil
	}
	var out []int
	for _, v := range versions {
		if v.Staged && v.Number != actor.Shown {
			out = append(out, v.Number)
		}
	}
	return out
}

// visible is ErrThreadNotFound for a thread on a version of hide.
func visible(hide []int, t *Thread) error {
	if slices.Contains(hide, t.Version) {
		return Errorf(ErrThreadNotFound, "%s has no thread #%d", t.Slug, t.Number)
	}
	return nil
}

// OpenCounts returns how many open threads each of the slugs has, for a
// caller that has already decided the reader may know.
func (s *Service) OpenCounts(ctx context.Context, slugs []string) (map[string]int, error) {
	if s.opts.Disabled || len(slugs) == 0 {
		return map[string]int{}, nil
	}
	return s.store.OpenCounts(ctx, slugs)
}

// OpenRequest starts a thread.
type OpenRequest struct {
	Slug string
	// Version is the version the comment is about; 0 is the published one.
	Version int
	// Path is the stored file behind the page.
	Path string
	// Anchor is what a browser recorded of the spot. Without one, Quote is
	// words of the file to point at, and neither is the whole page.
	Anchor *Anchor
	Quote  string
	Body   string
	// Key makes a repeat of the request return the thread the first one
	// made. A guest has none.
	Key string
}

// Open starts a thread with its first comment. A Quote that the file's text
// does not hold is ErrAnchorMismatch.
func (s *Service) Open(ctx context.Context, actor Actor, req OpenRequest) (*Thread, error) {
	a, versions, err := s.access(ctx, actor, req.Slug)
	if err != nil {
		return nil, err
	}
	if err := named(actor); err != nil {
		return nil, err
	}
	body, err := s.checkBody(req.Body)
	if err != nil {
		return nil, err
	}
	if t, err := s.keyed(ctx, actor, req.Slug, req.Key); t != nil || err != nil {
		return t, err
	}
	version := req.Version
	if version == 0 {
		version = a.PublishedVersion
	}
	if err := checkVersion(a, versions, version); err != nil {
		return nil, err
	}
	if slices.Contains(hidden(actor, versions), version) {
		return nil, artifact.Errorf(artifact.ErrVersionNotFound, "%s has no version %d", a.Slug, version)
	}
	path, err := artifact.ValidatePath(req.Path)
	if err != nil {
		return nil, err
	}
	if err := s.guestBudget(ctx, actor, req.Slug); err != nil {
		return nil, err
	}
	open, err := s.store.OpenCounts(ctx, []string{req.Slug})
	if err != nil {
		return nil, err
	}
	if open[req.Slug] >= s.opts.MaxOpenThreads {
		return nil, s.openLimit(req.Slug)
	}
	doc, err := s.document(ctx, actor.Actor, req.Slug, version, path)
	if err != nil {
		return nil, err
	}

	var anchor Anchor
	switch {
	case req.Anchor != nil:
		if anchor, err = req.Anchor.clean(version, path); err != nil {
			return nil, err
		}
	case req.Quote != "":
		if !doc.Readable {
			return nil, Errorf(ErrInvalid, "%s is not a page whose text can be quoted; leave the quote out to comment on the whole file", path)
		}
		q, ok := Locate(doc.Text, req.Quote)
		if !ok {
			return nil, Errorf(ErrAnchorMismatch, "the quote is not in the text of %s in version %d; copy the words as the "+
				"page shows them, without tags", path, version)
		}
		if anchor, err = (Anchor{Kind: AnchorText, Quote: &q}).clean(version, path); err != nil {
			return nil, err
		}
	default:
		anchor = PageAnchor(version, path)
	}
	// What the stored file does not hold is drawn by a script: no later
	// version can be compared with it.
	state, _ := Place(doc, anchor, Unknown)

	now := s.now()
	t := &Thread{Slug: req.Slug, Version: version, Path: path, Anchor: anchor, CreatedAt: now}
	c := &Comment{Kind: KindComment, Author: actor.author(), Body: body, Key: s.key(actor, req.Key), CreatedAt: now}
	err = s.store.CreateThread(ctx, req.Slug, t, c, state, s.opts.MaxOpenThreads)
	if errors.Is(err, ErrCommentLimit) {
		return nil, s.openLimit(req.Slug)
	}
	if err != nil {
		return nil, err
	}
	s.record(ctx, actor, audit.CommentCreate, req.Slug, t.Number, nil)
	return s.store.Thread(ctx, req.Slug, t.Number)
}

func (s *Service) openLimit(slug string) error {
	return Errorf(ErrCommentLimit, "%s has %d open threads, the most an artifact holds; resolve some first",
		slug, s.opts.MaxOpenThreads)
}

// ReplyRequest adds a comment to a thread.
type ReplyRequest struct {
	Slug   string
	Thread int
	Body   string
	// Resolve also resolves the thread, in Version or the latest version
	// when that is 0.
	Resolve bool
	Version int
	Key     string
}

// Reply adds a comment to an open thread.
func (s *Service) Reply(ctx context.Context, actor Actor, req ReplyRequest) (*Thread, error) {
	a, versions, err := s.access(ctx, actor, req.Slug)
	if err != nil {
		return nil, err
	}
	if err := named(actor); err != nil {
		return nil, err
	}
	body, err := s.checkBody(req.Body)
	if err != nil {
		return nil, err
	}
	if t, err := s.keyed(ctx, actor, req.Slug, req.Key); t != nil || err != nil {
		return t, err
	}
	version, err := resolvedIn(a, req.Version)
	if err != nil {
		return nil, err
	}
	if err := s.guestBudget(ctx, actor, req.Slug); err != nil {
		return nil, err
	}
	now := s.now()
	resolved := false
	hide := hidden(actor, versions)
	err = s.store.UpdateThread(ctx, req.Slug, req.Thread, s.opts.MaxOpenThreads, func(t *Thread) error {
		if err := visible(hide, t); err != nil {
			return err
		}
		if t.ResolvedAt != nil {
			return Errorf(ErrInvalid, "thread #%d is resolved; reopen it before replying", t.Number)
		}
		if err := s.checkClaim(actor, t, now); err != nil {
			return err
		}
		written := 0
		for _, c := range t.Comments {
			if c.Kind == KindComment {
				written++
			}
		}
		if written >= s.opts.MaxComments {
			return Errorf(ErrCommentLimit, "thread #%d has %d comments, the most a thread holds; open another",
				t.Number, s.opts.MaxComments)
		}
		t.Comments = append(t.Comments, Comment{Kind: KindComment, Author: actor.author(), Body: body,
			Key: s.key(actor, req.Key), CreatedAt: now})
		if req.Resolve {
			if err := mayResolve(actor, t); err != nil {
				return err
			}
			resolve(actor, t, version, now)
			resolved = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.record(ctx, actor, audit.CommentCreate, req.Slug, req.Thread, nil)
	if resolved {
		s.record(ctx, actor, audit.ThreadResolve, req.Slug, req.Thread, map[string]string{"version": strconv.Itoa(version)})
	}
	return s.store.Thread(ctx, req.Slug, req.Thread)
}

// ResolveRequest resolves threads, or with Reopen opens them again, or with
// Release gives up the actor's claims on them and changes nothing else.
type ResolveRequest struct {
	Slug    string
	Threads []int
	Reopen  bool
	Release bool
	// Version is the version that answers the threads; 0 is the latest.
	Version int
}

// Resolve applies req to each thread, each in its own transaction, and
// returns them in the order given. Doing it twice changes nothing more.
func (s *Service) Resolve(ctx context.Context, actor Actor, req ResolveRequest) ([]Thread, error) {
	a, versions, err := s.access(ctx, actor, req.Slug)
	if err != nil {
		return nil, err
	}
	if err := named(actor); err != nil {
		return nil, err
	}
	numbers, err := checkNumbers(req.Threads)
	if err != nil {
		return nil, err
	}
	if req.Reopen && req.Release {
		return nil, Errorf(ErrInvalid, "reopen and release are two requests")
	}
	version, err := resolvedIn(a, req.Version)
	if err != nil {
		return nil, err
	}
	hide := hidden(actor, versions)
	out := make([]Thread, 0, len(numbers))
	for _, n := range numbers {
		if !req.Release {
			if err := s.guestBudget(ctx, actor, req.Slug); err != nil {
				return nil, err
			}
		}
		now := s.now()
		action := ""
		err := s.store.UpdateThread(ctx, req.Slug, n, s.opts.MaxOpenThreads, func(t *Thread) error {
			if err := visible(hide, t); err != nil {
				return err
			}
			if err := s.checkClaim(actor, t, now); err != nil {
				return err
			}
			switch {
			case req.Release:
				t.Claim = nil
			case req.Reopen:
				if t.ResolvedAt == nil {
					return nil
				}
				if err := mayResolve(actor, t); err != nil {
					return err
				}
				if err := s.guestRows(actor, t); err != nil {
					return err
				}
				t.ResolvedAt, t.ResolvedIn = nil, 0
				t.Comments = append(t.Comments, Comment{Kind: KindReopen, Author: actor.author(), CreatedAt: now})
				action = audit.ThreadReopen
			default:
				if t.ResolvedAt != nil {
					return nil
				}
				if err := mayResolve(actor, t); err != nil {
					return err
				}
				if err := s.guestRows(actor, t); err != nil {
					return err
				}
				resolve(actor, t, version, now)
				action = audit.ThreadResolve
			}
			return nil
		})
		if err == ErrCommentLimit { //nolint:errorlint // the store's own refusal of a reopen, not one fn returned with a message
			return nil, s.openLimit(req.Slug)
		}
		if err != nil {
			return nil, err
		}
		switch action {
		case audit.ThreadResolve:
			s.record(ctx, actor, action, req.Slug, n, map[string]string{"version": strconv.Itoa(version)})
		case audit.ThreadReopen:
			s.record(ctx, actor, action, req.Slug, n, nil)
		}
		t, err := s.store.Thread(ctx, req.Slug, n)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, nil
}

// guestRows refuses a guest's resolve or reopen of a thread that holds
// Options.MaxComments rows of any kind.
func (s *Service) guestRows(actor Actor, t *Thread) error {
	if actor.Kind != AuthorGuest || len(t.Comments) < s.opts.MaxComments {
		return nil
	}
	return Errorf(ErrCommentLimit, "thread #%d has as many comments, resolves and reopens as a guest may add to", t.Number)
}

// Resolvable reports whether the actor may resolve the threads now, before a
// version that answers them is written: each exists, is theirs to resolve
// and is not another credential's work.
func (s *Service) Resolvable(ctx context.Context, actor Actor, slug string, threads []int) error {
	_, versions, err := s.access(ctx, actor, slug)
	if err != nil {
		return err
	}
	if err := named(actor); err != nil {
		return err
	}
	numbers, err := checkNumbers(threads)
	if err != nil {
		return err
	}
	now := s.now()
	for _, n := range numbers {
		t, err := s.store.Thread(ctx, slug, n)
		if err != nil {
			return err
		}
		if err := visible(hidden(actor, versions), t); err != nil {
			return err
		}
		if err := s.checkClaim(actor, t, now); err != nil {
			return err
		}
		if err := mayResolve(actor, t); err != nil {
			return err
		}
	}
	return nil
}

// Claim marks the open threads as the work of the actor's credential for
// Options.ClaimTTL, so another credential's reply or resolve is refused
// meanwhile. A thread another credential holds stays theirs: the threads
// are returned as they are afterwards, each with its claim.
func (s *Service) Claim(ctx context.Context, actor Actor, slug string, threads []int) ([]Thread, error) {
	if _, _, err := s.access(ctx, actor, slug); err != nil {
		return nil, err
	}
	if actor.Browser || actor.Kind == AuthorGuest || actor.Credential == "" {
		return nil, Errorf(ErrInvalid, "a claim belongs to a credential")
	}
	numbers, err := checkNumbers(threads)
	if err != nil {
		return nil, err
	}
	out := make([]Thread, 0, len(numbers))
	for _, n := range numbers {
		now := s.now()
		err := s.store.UpdateThread(ctx, slug, n, s.opts.MaxOpenThreads, func(t *Thread) error {
			if t.ResolvedAt != nil || (t.Claim.Held(now) && t.Claim.Credential != actor.Credential) {
				return nil
			}
			t.Claim = &Claim{Credential: actor.Credential, Handle: actor.Handle, Until: now.Add(s.opts.ClaimTTL)}
			return nil
		})
		if err != nil {
			return nil, err
		}
		t, err := s.store.Thread(ctx, slug, n)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, nil
}

// EditComment replaces the body of the actor's own comment, within
// EditWindow of writing it.
func (s *Service) EditComment(ctx context.Context, actor Actor, slug string, id int64, body string) (*Thread, error) {
	_, versions, err := s.access(ctx, actor, slug)
	if err != nil {
		return nil, err
	}
	if err := named(actor); err != nil {
		return nil, err
	}
	body, err = s.checkBody(body)
	if err != nil {
		return nil, err
	}
	number, err := s.store.CommentThread(ctx, slug, id)
	if err != nil {
		return nil, err
	}
	now := s.now()
	hide := hidden(actor, versions)
	err = s.store.UpdateThread(ctx, slug, number, s.opts.MaxOpenThreads, func(t *Thread) error {
		if slices.Contains(hide, t.Version) {
			return ErrCommentNotFound
		}
		c, err := ownComment(actor, t, id, now, false)
		if err != nil {
			return err
		}
		c.Body, c.EditedAt = body, &now
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.store.Thread(ctx, slug, number)
}

// DeleteComment removes the body of a comment and marks it deleted: the
// actor's own within EditWindow, and any for the artifact's owner and an
// admin. A thread left without a comment to read is resolved, and when a
// moderator's delete leaves a guest's thread so, its anchor keeps only the
// file it is on.
func (s *Service) DeleteComment(ctx context.Context, actor Actor, slug string, id int64) (*Thread, error) {
	a, versions, err := s.access(ctx, actor, slug)
	if err != nil {
		return nil, err
	}
	if err := named(actor); err != nil {
		return nil, err
	}
	number, err := s.store.CommentThread(ctx, slug, id)
	if err != nil {
		return nil, err
	}
	moderator := moderates(actor, a)
	now := s.now()
	resolved := false
	hide := hidden(actor, versions)
	err = s.store.UpdateThread(ctx, slug, number, s.opts.MaxOpenThreads, func(t *Thread) error {
		if slices.Contains(hide, t.Version) {
			return ErrCommentNotFound
		}
		c, err := ownComment(actor, t, id, now, moderator)
		if err != nil {
			return err
		}
		c.Body, c.DeletedAt = "", &now
		left := slices.ContainsFunc(t.Comments, func(c Comment) bool { return c.Kind == KindComment && c.DeletedAt == nil })
		if !left && moderator && t.Starter().Kind == AuthorGuest {
			t.Anchor = PageAnchor(t.Anchor.Version, t.Anchor.Path)
		}
		if !left && t.ResolvedAt == nil {
			resolve(actor, t, a.LatestVersion, now)
			resolved = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.record(ctx, actor, audit.CommentDelete, slug, number, map[string]string{"comment": strconv.FormatInt(id, 10)})
	if resolved {
		s.record(ctx, actor, audit.ThreadResolve, slug, number, map[string]string{"version": strconv.Itoa(a.LatestVersion)})
	}
	return s.store.Thread(ctx, slug, number)
}

// ownComment returns the thread's comment with id when the actor may change
// it now: their own within EditWindow, or any when any is set.
func ownComment(actor Actor, t *Thread, id int64, now time.Time, any bool) (*Comment, error) {
	for i := range t.Comments {
		c := &t.Comments[i]
		if c.ID != id {
			continue
		}
		if c.Kind != KindComment || c.DeletedAt != nil {
			return nil, ErrCommentNotFound
		}
		switch {
		case any, actor.MayEdit(c, now):
		case !actor.wrote(c):
			return nil, Errorf(ErrForbidden, "a comment is changed by whoever wrote it")
		default:
			return nil, Errorf(ErrForbidden, "a comment can be changed for %d minutes after it was written", int(EditWindow.Minutes()))
		}
		return c, nil
	}
	return nil, ErrCommentNotFound
}

// MayEdit reports whether the actor may change comment c at now: it is
// their own, still there, and written within EditWindow.
func (a Actor) MayEdit(c *Comment, now time.Time) bool {
	return c.Kind == KindComment && c.DeletedAt == nil && a.wrote(c) && now.Sub(c.CreatedAt) <= EditWindow
}

// MayResolve reports whether the actor may resolve and reopen t: a user any
// thread, a guest the threads they started.
func (a Actor) MayResolve(t *Thread) bool {
	if a.Kind != AuthorGuest {
		return true
	}
	starter := t.Starter()
	return a.Guest != nil && a.Guest.ID != 0 && starter.Kind == AuthorGuest && starter.GuestID == a.Guest.ID
}

func mayResolve(actor Actor, t *Thread) error {
	if !actor.MayResolve(t) {
		return Errorf(ErrForbidden, "a guest resolves and reopens the threads they started")
	}
	return nil
}

// Standing is what an actor may do on an artifact beyond their own
// comments, and the versions a reader is told about.
type Standing struct {
	// Moderator may delete any comment: the artifact's owner, and an admin.
	Moderator        bool
	PublishedVersion int
	LatestVersion    int
}

// Standing returns the actor's standing on the artifact.
func (s *Service) Standing(ctx context.Context, actor Actor, slug string) (Standing, error) {
	a, _, err := s.access(ctx, actor, slug)
	if err != nil {
		return Standing{}, err
	}
	return Standing{Moderator: moderates(actor, a), PublishedVersion: a.PublishedVersion, LatestVersion: a.LatestVersion}, nil
}

func moderates(actor Actor, a *artifact.Artifact) bool {
	return actor.Kind != AuthorGuest && (actor.Admin || actor.Handle == a.OwnerHandle)
}

// MaxGuestsPerLink bounds the names typed on one share link, and the names
// typed in a day on one artifact by guests who came by no link.
const MaxGuestsPerLink = 200

// guestTokenBytes is the size of the secret a guest's browser keeps.
const guestTokenBytes = 32

func hashGuestToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewGuest names a person who came through the artifact's share link with
// prefix, which the caller has checked carries the right to comment, or with
// prefix "" one who opened a page anyone may comment on. It returns the
// guest and the token that finds them again with Guest: a secret for their
// browser alone.
func (s *Service) NewGuest(ctx context.Context, slug, prefix, name string) (*Guest, string, error) {
	if s.opts.Disabled {
		return nil, "", ErrDisabled
	}
	name, err := CleanGuestName(name)
	if err != nil {
		return nil, "", err
	}
	var secret [guestTokenBytes]byte
	_, _ = rand.Read(secret[:]) // never fails (crypto/rand panics on failure)
	token := hex.EncodeToString(secret[:])
	g := &Guest{Name: name}
	err = s.store.CreateGuest(ctx, slug, prefix, g, hashGuestToken(token), s.now(), MaxGuestsPerLink)
	if errors.Is(err, ErrCommentLimit) && prefix == "" {
		return nil, "", Errorf(ErrCommentLimit, "this page has had as many new names as it takes in a day; try again tomorrow")
	}
	if errors.Is(err, ErrCommentLimit) {
		return nil, "", Errorf(ErrCommentLimit, "this share link has had as many names as it takes; ask for a new link")
	}
	if err != nil {
		return nil, "", err
	}
	return g, token, nil
}

// Guest returns the guest of the artifact that a token from NewGuest names.
// ErrGuestNotFound for any other.
func (s *Service) Guest(ctx context.Context, slug, token string) (*Guest, error) {
	if s.opts.Disabled {
		return nil, ErrDisabled
	}
	if len(token) != 2*guestTokenBytes {
		return nil, ErrGuestNotFound
	}
	return s.store.Guest(ctx, slug, hashGuestToken(token))
}

// resolve marks t resolved in version by the actor, which ends any claim.
func resolve(actor Actor, t *Thread, version int, now time.Time) {
	t.ResolvedAt, t.ResolvedIn, t.Claim = &now, version, nil
	t.Comments = append(t.Comments, Comment{Kind: KindResolve, Author: actor.author(), CreatedAt: now})
}

// checkClaim refuses a write to a thread another credential holds. A person
// in a browser is never stopped by one.
func (s *Service) checkClaim(actor Actor, t *Thread, now time.Time) error {
	if actor.Browser || !t.Claim.Held(now) || t.Claim.Credential == actor.Credential {
		return nil
	}
	return Errorf(ErrThreadClaimed, "thread #%d is claimed by %s until %s; work on another, or wait",
		t.Number, t.Claim.Handle, t.Claim.Until.Format(time.RFC3339))
}

func (s *Service) checkBody(body string) (string, error) {
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if body == "" {
		return "", Errorf(ErrInvalid, "a comment needs a body")
	}
	if len(body) > s.opts.MaxBody {
		return "", Errorf(ErrInvalid, "the comment is longer than %d bytes", s.opts.MaxBody)
	}
	return body, checkText("the comment", body, true)
}

// key is the idempotency key a comment is stored with: a guest's request
// has none, since the key is found again by the user.
func (s *Service) key(actor Actor, key string) string {
	if actor.Kind == AuthorGuest {
		return ""
	}
	return key
}

// keyed returns the thread of the comment the actor wrote with key, or nil
// when there is none.
func (s *Service) keyed(ctx context.Context, actor Actor, slug, key string) (*Thread, error) {
	if s.key(actor, key) == "" {
		return nil, nil
	}
	if len(key) > MaxKeyBytes {
		return nil, Errorf(ErrInvalid, "the idempotency key is longer than %d bytes", MaxKeyBytes)
	}
	if err := checkText("the idempotency key", key, false); err != nil {
		return nil, err
	}
	c, err := s.store.KeyedComment(ctx, slug, actor.Handle, key)
	if errors.Is(err, ErrCommentNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.store.Thread(ctx, slug, c.Thread)
}

// guestBudget refuses a guest's comment once the guests of their share link,
// or the artifact's guests without one, have written
// Options.GuestCommentsPerDay in the last day.
func (s *Service) guestBudget(ctx context.Context, actor Actor, slug string) error {
	if actor.Kind != AuthorGuest {
		return nil
	}
	n, err := s.store.GuestComments(ctx, slug, actor.Guest.LinkPrefix, s.now().Add(-24*time.Hour))
	if err != nil {
		return err
	}
	if n >= s.opts.GuestCommentsPerDay && actor.Guest.LinkPrefix == "" {
		return Errorf(ErrCommentLimit, "guests have written %d comments on this page today, the most it takes in a day", s.opts.GuestCommentsPerDay)
	}
	if n >= s.opts.GuestCommentsPerDay {
		return Errorf(ErrCommentLimit, "this share link has had its %d comments for the day", s.opts.GuestCommentsPerDay)
	}
	return nil
}

// document reads the file at path of a version as the page it is served
// as. The Document is unreadable for a file that is no page of text.
func (s *Service) document(ctx context.Context, actor artifact.Actor, slug string, version int, path string) (*Document, error) {
	f, rc, err := s.arts.OpenFile(ctx, actor, slug, path, version)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	media, _, _ := mime.ParseMediaType(f.ContentType)
	plain, page := media == "text/plain", media == "text/html"
	rendered := s.opts.Render != nil && !plain && !page && strings.HasPrefix(media, "text/")
	if (!plain && !page && !rendered) || f.Size > maxTextBytes {
		return &Document{}, nil
	}
	b, err := io.ReadAll(io.LimitReader(rc, maxTextBytes))
	if err != nil {
		return nil, err
	}
	switch {
	case plain:
		return TextDocument(b), nil
	case rendered:
		out, ok := s.opts.Render(f.Path, b)
		if !ok {
			return &Document{}, nil
		}
		b = out
	}
	return ParseDocument(b), nil
}

// Report is what a version did to an artifact's open threads.
type Report struct {
	// Open counts the open threads.
	Open int
	// Moved, Gone and Unknown are the numbers of the open threads the
	// version left in that state; the rest it holds as they were written.
	Moved, Gone, Unknown []int
}

// Track looks for every open thread of the artifact in a version of it and
// records where the version leaves each: Bound, Moved, Gone or Unknown. It
// resolves nothing: a thread whose words are gone is, most often, answered,
// and it is for whoever changed the page to say so.
func (s *Service) Track(ctx context.Context, slug string, version int) error {
	if s.opts.Disabled {
		return nil
	}
	docs := map[string]*Document{}
	var placed []Placed
	for cursor := ""; ; {
		page, err := s.store.Threads(ctx, Query{Slug: slug, Status: StatusOpen, Cursor: cursor, Limit: MaxListLimit})
		if err != nil {
			return err
		}
		for _, t := range page.Threads {
			doc, read := docs[t.Path]
			if !read {
				doc, err = s.document(ctx, artifact.System, slug, version, t.Path)
				if errors.Is(err, artifact.ErrFileNotFound) {
					doc, err = nil, nil
				}
				if err != nil {
					return err
				}
				docs[t.Path] = doc
			}
			// The anchor to look for is the one the version before left:
			// words that moved once are followed from where they went.
			anchor, before := t.Anchor, ""
			if p := t.Placement; p != nil {
				before = p.State
				if p.State == Bound || p.State == Moved {
					anchor = p.Anchor
				}
			}
			state, found := Place(doc, anchor, before)
			found.Version, found.Path = version, t.Path
			placed = append(placed, Placed{Thread: t.Number, State: state, Anchor: found})
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	if len(placed) == 0 {
		return nil
	}
	return s.store.SetPlacements(ctx, slug, version, placed)
}

// Report returns what a version did to the artifact's open threads, for a
// caller that has already decided the reader may know.
func (s *Service) Report(ctx context.Context, slug string, version int) (Report, error) {
	if s.opts.Disabled {
		return Report{}, nil
	}
	return s.store.Report(ctx, slug, version)
}

func checkVersion(a *artifact.Artifact, versions []artifact.Version, version int) error {
	if version <= 0 {
		return Errorf(ErrInvalid, "%s has no published version; name the version the comment is about", a.Slug)
	}
	if !slices.ContainsFunc(versions, func(v artifact.Version) bool { return v.Number == version }) {
		return artifact.Errorf(artifact.ErrVersionNotFound, "%s has no version %d; its latest is %d", a.Slug, version, a.LatestVersion)
	}
	return nil
}

// resolvedIn is the version a resolve names: the latest unless one is given.
func resolvedIn(a *artifact.Artifact, version int) (int, error) {
	switch {
	case version == 0:
		return a.LatestVersion, nil
	case version < 0 || version > a.LatestVersion:
		return 0, artifact.Errorf(artifact.ErrVersionNotFound, "%s has no version %d; its latest is %d", a.Slug, version, a.LatestVersion)
	}
	return version, nil
}

// checkNumbers returns the thread numbers without repeats, in the order
// given.
func checkNumbers(threads []int) ([]int, error) {
	if len(threads) == 0 {
		return nil, Errorf(ErrInvalid, "name at least one thread")
	}
	if len(threads) > MaxThreadsPerCall {
		return nil, Errorf(ErrInvalid, "at most %d threads in one request", MaxThreadsPerCall)
	}
	out := make([]int, 0, len(threads))
	for _, n := range threads {
		if n <= 0 {
			return nil, Errorf(ErrInvalid, "a thread's number is 1 or more")
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}
