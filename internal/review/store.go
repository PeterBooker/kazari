package review

import (
	"context"
	"time"
)

// Store is the persistence contract of threads, their comments and the
// guests who write them, checked by storetest.Run. Each method owns its
// transaction. Artifacts are named by slug and users by handle, and the
// caller passes the time so the store never reads the clock. An unknown
// slug is artifact.ErrNotFound.
type Store interface {
	// CreateThread adds t to the artifact with its first comment c and its
	// placement on t.Version in state. It sets t.Number to the artifact's
	// next, c.ID and c.Thread. ErrCommentLimit, with nothing written, when
	// maxOpen > 0 and the artifact has that many open threads. ErrInvalid
	// for an author the store does not know.
	CreateThread(ctx context.Context, slug string, t *Thread, c *Comment, state string, maxOpen int) error

	// Thread returns the thread with every comment, oldest first, and its
	// newest placement. ErrThreadNotFound.
	//
	// Every method that returns threads leaves the name of a guest out of
	// the rows of a thread without a comment to read.
	Thread(ctx context.Context, slug string, number int) (*Thread, error)

	// Threads returns one page of the artifact's threads in the order of
	// their numbers, those written on a version of q.Hide left out.
	// ErrInvalid for a cursor that is not one.
	Threads(ctx context.Context, q Query) (Page, error)

	// Inbox returns one page of the open threads on the artifacts the user
	// with handle owns, created or updated, those in the bin and those whose
	// slugs match none of slugs (see artifact.MatchSlug; empty matches all)
	// left out: the thread with the newest comment first, each with its
	// first comment. ErrInvalid for a cursor that is not one.
	Inbox(ctx context.Context, handle string, slugs []string, cursor string, limit int) (Page, error)

	// UpdateThread calls fn on the thread as Thread returns it and, when fn
	// returns nil, writes in one transaction what fn may change: ResolvedAt
	// and ResolvedIn, the Claim, the Anchor, the Body, EditedAt and DeletedAt
	// of the comments it was given, and the comments fn appended, whose IDs
	// it sets. A changed Anchor also becomes the anchor of each of the
	// thread's placements, with the placement's version. An error from fn
	// writes nothing and is returned as is. ErrThreadNotFound, and
	// ErrCommentLimit, with nothing written, when fn opened a resolved
	// thread, maxOpen > 0 and the artifact has that many open threads.
	UpdateThread(ctx context.Context, slug string, number, maxOpen int, fn func(t *Thread) error) error

	// SetPlacements records where a version leaves each of the artifact's
	// threads named, in one transaction, replacing what it held for them.
	// A number without a thread is passed over.
	SetPlacements(ctx context.Context, slug string, version int, placed []Placed) error

	// Report counts the artifact's open threads and names those a version
	// left Moved, Gone or Unknown, in the order of their numbers.
	Report(ctx context.Context, slug string, version int) (Report, error)

	// Activity returns the rows after q.After that q's listener hears of,
	// oldest first: no deleted comment, and nothing of an artifact in the
	// bin. An unknown user or slug hears nothing.
	Activity(ctx context.Context, q ActivityQuery) (ActivityPage, error)

	// Unseen returns, by slug, the numbers of the open threads on the
	// artifacts with slugs that hold a row the user with handle has not
	// seen: one newer than MarkSeen last recorded for them, and not one they
	// wrote themselves as a member.
	Unseen(ctx context.Context, handle string, slugs []string) (map[string][]int, error)

	// MarkSeen records that the user with handle has seen every comment
	// the artifact has now. An unknown user is passed over.
	MarkSeen(ctx context.Context, handle, slug string) error

	// CommentThread returns the number of the artifact's thread that holds
	// the comment. ErrCommentNotFound.
	CommentThread(ctx context.Context, slug string, id int64) (int, error)

	// KeyedComment returns the comment the user with handle wrote on the
	// artifact with an idempotency key. ErrCommentNotFound.
	KeyedComment(ctx context.Context, slug, handle, key string) (*Comment, error)

	// OpenCounts returns how many open threads each of the slugs has. A
	// slug without one is left out.
	OpenCounts(ctx context.Context, slugs []string) (map[string]int, error)

	// CreateGuest adds g to the artifact, to be found by cookieHash, and
	// sets g.ID, g.LinkPrefix and g.Link: a guest of the artifact's share
	// link with prefix, or with prefix "" one who came by no link.
	// artifact.ErrLinkNotFound when the artifact has no such link, and
	// ErrCommentLimit, with nothing written, when max > 0 and the link has
	// that many guests, or that many came by no link in the day before at.
	CreateGuest(ctx context.Context, slug, prefix string, g *Guest, cookieHash string, at time.Time, max int) error

	// Guest returns the guest of the artifact whose cookie hashes to
	// cookieHash, whatever the state of their link. ErrGuestNotFound.
	Guest(ctx context.Context, slug, cookieHash string) (*Guest, error)

	// GuestComments counts the rows (comments, resolves and reopens) that
	// guests of the artifact's share link with prefix, or with prefix "" its
	// guests without a link, have written since a time, deleted ones
	// included.
	GuestComments(ctx context.Context, slug, prefix string, since time.Time) (int, error)
}
