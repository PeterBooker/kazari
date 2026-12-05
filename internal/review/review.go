// Package review is the comments people and agents leave on an artifact:
// threads, what each points at, where a new version left it, the Store
// contract and the Service that holds the rules. It knows nothing of HTTP,
// MCP or SQLite.
package review

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/artifact"
)

// Who wrote a comment.
const (
	AuthorMember = "member"
	AuthorGuest  = "guest"
	AuthorAgent  = "agent"
)

// What a row of a thread records. A resolve and a reopen are rows too, so
// a comment's ID is one increasing cursor over everything that happens.
const (
	KindComment = "comment"
	KindResolve = "resolve"
	KindReopen  = "reopen"
)

// The filter of a listing by a thread's state.
const (
	StatusOpen     = "open"
	StatusResolved = "resolved"
	StatusAll      = "all"
)

// Where a version left a thread's anchor.
const (
	// Bound is the anchor found as it was written.
	Bound = "bound"
	// Moved is similar text found in its place; the placement holds it.
	Moved = "moved"
	// Gone is a file that has text and nothing like the anchor, or no file.
	Gone = "gone"
	// Unknown is an anchor the stored file never held, as on a page that
	// builds its content with script: only a browser can say.
	Unknown = "unknown"
)

const (
	// MaxQuote and QuoteContext are characters: the quote a comment points
	// at, and the text kept either side of it.
	MaxQuote     = 1024
	QuoteContext = 32
	// MaxGuestName is characters.
	MaxGuestName = 60
	// EditWindow is how long after writing a comment its author may change
	// or delete it.
	EditWindow = 15 * time.Minute

	DefaultListLimit = 20
	MaxListLimit     = 100
	// MaxThreadsPerCall bounds the threads one resolve or claim names.
	MaxThreadsPerCall = 100
	// MaxKeyBytes bounds an idempotency key.
	MaxKeyBytes = 128
	// MaxEvents bounds the rows one call to Events returns.
	MaxEvents = 100
)

// Thread is a run of comments about one spot of one file.
type Thread struct {
	Slug string
	// Number is the thread's number in its artifact, shown as #3.
	Number int
	// Version and Path are where it was written: the version shown and the
	// stored file behind the page.
	Version int
	Path    string
	Anchor  Anchor

	CreatedAt  time.Time
	ResolvedAt *time.Time
	// ResolvedIn is the version that answered the thread, 0 while it is open.
	ResolvedIn int
	// Claim is who is working on the thread, nil for nobody. It may have
	// run out: see Claim.Held.
	Claim *Claim

	// Comments are oldest first: every row of the thread, or the first
	// alone in a listing that did not ask for more.
	Comments []Comment
	// CommentCount counts the comments people can read: not the resolves
	// and reopens, and not the deleted ones.
	CommentCount int
	// Placement is where a version left the anchor: the newest one, or the
	// newest at or before Query.At. Nil when there is none.
	Placement *Placement
}

// Status is StatusOpen or StatusResolved.
func (t *Thread) Status() string {
	if t.ResolvedAt != nil {
		return StatusResolved
	}
	return StatusOpen
}

// Starter is the author of the thread's first comment.
func (t *Thread) Starter() Author {
	if len(t.Comments) == 0 {
		return Author{}
	}
	return t.Comments[0].Author
}

// Claim is a credential working on a thread until a time.
type Claim struct {
	// Credential is the artifact.Actor.Credential that holds it and Handle
	// the user it belongs to.
	Credential string
	Handle     string
	Until      time.Time
}

// Held reports whether the claim still stands at now.
func (c *Claim) Held(now time.Time) bool { return c != nil && now.Before(c.Until) }

// Comment is one row of a thread.
type Comment struct {
	ID int64
	// Thread is the number of the thread it belongs to.
	Thread int
	Kind   string
	Author Author
	// Body is plain text, empty for a resolve, a reopen and a deleted
	// comment.
	Body string
	// Key is the idempotency key it was written with.
	Key       string
	CreatedAt time.Time
	EditedAt  *time.Time
	DeletedAt *time.Time
}

// Author is who wrote a comment.
type Author struct {
	Kind string
	// Name is what a reader is shown: a user's display name, or their
	// handle without one, and the name a guest typed.
	Name string
	// Handle is the user who wrote it, or whose credential an agent used;
	// empty for a guest.
	Handle string
	// Credential is what an agent or a command wrote it with.
	Credential string
	// GuestID, LinkPrefix and Link are a guest's row and the share link
	// they came through, by its prefix and its label.
	GuestID    int64
	LinkPrefix string
	Link       string
}

// Guest is a person who comments through a share link under a name they
// typed.
type Guest struct {
	ID         int64
	Name       string
	LinkPrefix string
	// Link is the link's label.
	Link string
}

// Activity is one row of a thread as a listener hears of it: what happened
// and where, never the words.
type Activity struct {
	// ID is the row's, the cursor a listener resumes from.
	ID   int64
	Kind string
	Slug string
	// Thread is the thread's number and Version the version it was written
	// on.
	Thread     int
	Version    int
	AuthorKind string
	CreatedAt  time.Time
}

// ActivityQuery asks for the rows after one a listener has heard.
type ActivityQuery struct {
	// Handle is the user who listens. Without Slug they hear of the
	// artifacts they own, created or updated, as their inbox lists them.
	Handle string
	Slug   string
	// Kind keeps the rows of one kind; "" keeps all.
	Kind string
	// After is the last row heard.
	After int64
	// Since, unless zero, leaves out the rows written before it.
	Since time.Time
	// NotBy is a credential whose own rows are left out; "" leaves none.
	NotBy string
	// Slugs keeps the rows of the artifacts whose slugs match one of these
	// patterns (see artifact.MatchSlug); empty keeps all.
	Slugs []string
	Limit int
}

// ActivityPage is the rows that matched, oldest first.
type ActivityPage struct {
	Rows []Activity
	// More says rows past the limit matched too.
	More bool
	// Skipped says rows matched that Since left out.
	Skipped bool
	// Head is the newest row, deleted or not, of the artifacts the query
	// listens to, those in the bin included, when the page was read: a
	// listener who has heard the whole page resumes from it.
	Head int64
}

// Placement is where a version left a thread's anchor.
type Placement struct {
	Version int
	State   string
	// Anchor is the anchor as that version holds it: the thread's own when
	// Bound, the text found in its place when Moved.
	Anchor Anchor
}

// Placed is where a version leaves the thread with a number.
type Placed struct {
	Thread int
	State  string
	Anchor Anchor
}

// Query filters a listing of an artifact's threads, in the order of their
// numbers.
type Query struct {
	Slug string
	// Status is StatusOpen (the default), StatusResolved or StatusAll.
	Status string
	// Version keeps the threads written on that version; 0 keeps all.
	Version int
	// Path keeps the threads on that file; "" keeps all.
	Path string
	// At bounds the placement of each thread: the newest at or before this
	// version, 0 for the newest.
	At int
	// Hide leaves out the threads written on these versions.
	Hide []int
	// Full returns every comment of each thread, not the first alone.
	Full   bool
	Cursor string
	Limit  int // 0 = DefaultListLimit; capped at MaxListLimit
}

// Page is one page of a listing.
type Page struct {
	Threads    []Thread
	NextCursor string // empty on the last page
}

// Actor is who reads or writes a thread.
type Actor struct {
	// Actor is the user and the credential, as the artifact service takes
	// them; zero for a guest.
	artifact.Actor
	// Kind is what a comment by this actor is stored as.
	Kind string
	// Guest is set when Kind is AuthorGuest.
	Guest *Guest
	// Browser is a person on a page under review, whom its gate has let in. A
	// claim never stops them.
	Browser bool
	// Shown is the version the host a guest is on shows. A guest reads the
	// threads of a staged version only on that version's host.
	Shown int
}

func (a Actor) author() Author {
	if a.Kind == AuthorGuest && a.Guest != nil {
		return Author{Kind: AuthorGuest, Name: a.Guest.Name, GuestID: a.Guest.ID, LinkPrefix: a.Guest.LinkPrefix, Link: a.Guest.Link}
	}
	return Author{Kind: a.Kind, Name: a.Handle, Handle: a.Handle, Credential: a.Credential}
}

// wrote reports whether c is the actor's own.
func (a Actor) wrote(c *Comment) bool {
	if a.Kind != c.Author.Kind {
		return false
	}
	if a.Kind == AuthorGuest {
		return a.Guest != nil && a.Guest.ID != 0 && a.Guest.ID == c.Author.GuestID
	}
	return a.Handle != "" && a.Handle == c.Author.Handle
}

// checkText refuses text that is not UTF-8 or holds a control character
// other than, when multiline, a line break and a tab.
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

// CleanGuestName returns the name a guest typed with its spaces collapsed,
// or ErrInvalid unless it is 1 to MaxGuestName characters.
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
