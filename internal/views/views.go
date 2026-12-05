// Package views counts page views of artifacts: views, visitors a day, files and which members opened a
// members page. A Recorder counts in memory and a scheduled Flush adds to a Store in daily buckets; a
// Service reads them back.
package views

import (
	"context"
	"time"
)

type Via string

const (
	ViaPublic    Via = "public"
	ViaMember    Via = "member"
	ViaShareLink Via = "share_link"
	// ViaKey is an API key in the request: a tool, never a view.
	ViaKey Via = "key"
)

// Handle is the member's, or the key owner's for ViaKey. Link is the share link's prefix, with its label
// and whether it carries the right to comment. NoReview marks a member who signed in with an API key
// lacking artifacts:review.
type Access struct {
	Via        Via
	Handle     string
	Link       string
	LinkLabel  string
	MayComment bool
	NoReview   bool
}

type Hit struct {
	ArtifactID int64
	Path       string // the stored file served
	Access     Access
	// IP and UA are hashed in memory, never stored.
	IP, UA string
}

func Day(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

type DayCount struct {
	ArtifactID  int64
	Day         time.Time
	Views       int64
	Visitors    int64
	MemberViews int64
	LinkViews   int64
}

type PathCount struct {
	ArtifactID int64
	Day        time.Time
	Path       string
	Views      int64
}

type ReaderCount struct {
	ArtifactID      int64
	Handle          string
	FirstAt, LastAt time.Time
	Views           int64
}

// Batch is what a Flush adds: every count is added to what is stored.
type Batch struct {
	Days    []DayCount
	Paths   []PathCount
	Readers []ReaderCount
}

func (b Batch) Empty() bool { return len(b.Days) == 0 && len(b.Paths) == 0 && len(b.Readers) == 0 }

// Totals are counts summed over a range of days. Visitors is the sum of
// each day's visitors.
type Totals struct {
	Views, Visitors, MemberViews, LinkViews int64
}

type DayTotals struct {
	Day time.Time
	Totals
}

type ArtifactTotals struct {
	Slug string
	Totals
}

type FileViews struct {
	Path  string
	Views int64
}

type Reader struct {
	Handle, Name    string
	FirstAt, LastAt time.Time
	Views           int64
}

// Store keeps the counts; sqlite.ViewStore implements it. Ranges are days in [from, to). Methods for one
// slug return artifact.ErrNotFound for an unknown slug.
type Store interface {
	AddViews(ctx context.Context, b Batch) error
	PruneViews(ctx context.Context, before time.Time) (int64, error)

	InstanceDays(ctx context.Context, from, to time.Time) ([]DayTotals, error)
	TopArtifacts(ctx context.Context, from, to time.Time, limit int) ([]ArtifactTotals, error)
	ArtifactSums(ctx context.Context, slugs []string, from, to time.Time) (map[string]Totals, error)
	ArtifactDays(ctx context.Context, slug string, from, to time.Time) ([]DayTotals, error)
	TopPaths(ctx context.Context, slug string, from, to time.Time, limit int) ([]FileViews, error)
	Readers(ctx context.Context, slug string, limit int) ([]Reader, error)
}
