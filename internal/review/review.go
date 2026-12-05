// Package review is the comments people and agents leave on an artifact:
// threads, their anchors and the Service that holds the rules, its queries,
// its client commands and the routes and tools Register adds to the surfaces.
package review

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/artifact"
)

const (
	AuthorMember = "member"
	AuthorGuest  = "guest"
	AuthorAgent  = "agent"
)

// A resolve and a reopen are rows too, so a comment's ID is one increasing
// cursor over everything that happens.
const (
	KindComment = "comment"
	KindResolve = "resolve"
	KindReopen  = "reopen"
)

const (
	StatusOpen     = "open"
	StatusResolved = "resolved"
	StatusAll      = "all"
)

// Where a version left a thread's anchor.
const (
	Bound = "bound"
	// Moved: similar text found in its place; the placement holds it.
	Moved = "moved"
	// Gone: a file with text and nothing like the anchor, or no file.
	Gone = "gone"
	// Unknown is an anchor the stored file never held, as on a page that
	// builds its content with script: only a browser can say.
	Unknown = "unknown"
)

const (
	// MaxQuote and QuoteContext are in characters.
	MaxQuote     = 1024
	QuoteContext = 32
	MaxGuestName = 60
	EditWindow   = 15 * time.Minute

	DefaultListLimit  = 20
	MaxListLimit      = 100
	MaxThreadsPerCall = 100
	MaxKeyBytes       = 128
	MaxEvents         = 100
)

type Thread struct {
	Slug string
	// Number is per artifact, shown as #3.
	Number int
	// Path is the stored file behind the page.
	Version int
	Path    string
	Anchor  Anchor

	CreatedAt  time.Time
	ResolvedAt *time.Time
	// ResolvedIn is 0 while open.
	ResolvedIn int
	// Claim may have run out: see Claim.Held.
	Claim *Claim

	// Comments are oldest first: every row, or the first alone in a listing.
	Comments []Comment
	// CommentCount excludes resolves, reopens and deleted comments.
	CommentCount int
	// Placement is the newest, or the newest at or before Query.At; nil when none.
	Placement *Placement
}

func (t *Thread) Status() string {
	if t.ResolvedAt != nil {
		return StatusResolved
	}
	return StatusOpen
}

func (t *Thread) Starter() Author {
	if len(t.Comments) == 0 {
		return Author{}
	}
	return t.Comments[0].Author
}

type Claim struct {
	Credential string
	Handle     string
	Until      time.Time
}

func (c *Claim) Held(now time.Time) bool { return c != nil && now.Before(c.Until) }

type Comment struct {
	ID     int64
	Thread int
	Kind   string
	Author Author
	// Body is plain text, empty for a resolve, reopen or deleted comment.
	Body string
	// Key is the idempotency key.
	Key       string
	CreatedAt time.Time
	EditedAt  *time.Time
	DeletedAt *time.Time
}

type Author struct {
	Kind string
	// Name is what a reader is shown: display name, else handle, or the name a
	// guest typed.
	Name string
	// Handle is empty for a guest.
	Handle     string
	Credential string
	GuestID    int64
	LinkPrefix string
	Link       string
}

type Guest struct {
	ID         int64
	Name       string
	LinkPrefix string
	Link       string
}

// Activity is what happened and where, never the words.
type Activity struct {
	// ID is the cursor a listener resumes from.
	ID         int64
	Kind       string
	Slug       string
	Thread     int
	Version    int
	AuthorKind string
	CreatedAt  time.Time
}

type ActivityQuery struct {
	// Without Slug the user hears of the artifacts they own, as their inbox lists them.
	Handle string
	Slug   string
	// "" keeps all kinds.
	Kind  string
	After int64
	// Since leaves out earlier rows unless zero.
	Since time.Time
	// NotBy is a credential whose own rows are left out.
	NotBy string
	// Slugs are artifact.MatchSlug patterns; empty keeps all.
	Slugs []string
	Limit int
}

type ActivityPage struct {
	Rows []Activity
	More bool
	// Skipped means rows matched that Since left out.
	Skipped bool
	// Head is the newest row of the artifacts listened to, deleted or binned
	// included: a listener who has heard the whole page resumes from it.
	Head int64
}

type Placement struct {
	Version int
	State   string
	// Anchor is the thread's own when Bound, the text found in its place when Moved.
	Anchor Anchor
}

type Placed struct {
	Thread int
	State  string
	Anchor Anchor
}

type Query struct {
	Slug string
	// Status defaults to StatusOpen.
	Status string
	// Version, Path: zero values keep all.
	Version int
	Path    string
	// At bounds each placement: the newest at or before it, 0 for the newest.
	At     int
	Hide   []int
	Full   bool
	Cursor string
	Limit  int // 0 = DefaultListLimit; capped at MaxListLimit
}

type Page struct {
	Threads    []Thread
	NextCursor string // empty on the last page
}

// Actor is who reads or writes a thread.
type Actor struct {
	// Zero for a guest.
	artifact.Actor
	Kind  string
	Guest *Guest
	// Browser is a person on a page under review whom its gate let in; a claim
	// never stops them.
	Browser bool
	// Shown is the version the guest's host shows; a staged version's threads
	// are read only on its own host.
	Shown int
}

func (a Actor) author() Author {
	if a.Kind == AuthorGuest && a.Guest != nil {
		return Author{Kind: AuthorGuest, Name: a.Guest.Name, GuestID: a.Guest.ID, LinkPrefix: a.Guest.LinkPrefix, Link: a.Guest.Link}
	}
	return Author{Kind: a.Kind, Name: a.Handle, Handle: a.Handle, Credential: a.Credential}
}

func (a Actor) wrote(c *Comment) bool {
	if a.Kind != c.Author.Kind {
		return false
	}
	if a.Kind == AuthorGuest {
		return a.Guest != nil && a.Guest.ID != 0 && a.Guest.ID == c.Author.GuestID
	}
	return a.Handle != "" && a.Handle == c.Author.Handle
}

// checkText allows, when multiline, a line break and a tab.
func checkText(field, s string, multiline bool) error {
	if !utf8.ValidString(s) {
		return Errorf(ErrInvalid, "%s is not valid UTF-8", field)
	}
	for _, r := range s {
		if multiline && (r == '\n' || r == '\t') {
			continue
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return Errorf(ErrInvalid, "%s contains the control character U+%04X", field, r)
		}
	}
	return nil
}

func CleanGuestName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if err := checkText("the name", name, false); err != nil {
		return "", err
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > MaxGuestName {
		return "", Errorf(ErrInvalid, "a name is 1 to %d characters", MaxGuestName)
	}
	return name, nil
}
