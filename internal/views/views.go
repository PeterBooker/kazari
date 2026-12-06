// Package views counts page views of artifacts: views, visitors a day, files and which members opened a
// members page. A Recorder counts in memory and a scheduled Flush adds to the database in daily buckets; a
// Service reads them back.
package views

import (
	"time"

	"github.com/PeterBooker/kazari/internal/gate"
)

type Hit struct {
	ArtifactID int64
	Path       string // the stored file served
	Access     gate.Access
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

// InstanceCount is a day's visitors of any page, each once.
type InstanceCount struct {
	Day      time.Time
	Visitors int64
}

// Batch is what a Flush adds: every count is added to what is stored.
type Batch struct {
	Days     []DayCount
	Paths    []PathCount
	Readers  []ReaderCount
	Instance []InstanceCount
}

// Totals are counts summed over a range of days. Visitors is the sum of
// each day's visitors: one person on three days counts three times.
type Totals struct {
	Views       int64 `json:"views"`
	Visitors    int64 `json:"visitors"`
	MemberViews int64 `json:"member_views"`
	LinkViews   int64 `json:"link_views"`
}

// DayTotals' InstanceVisitors is the instance's visitors that day, each once: set in an
// instance summary, on the days counted since it was kept.
type DayTotals struct {
	Day time.Time
	Totals
	InstanceVisitors *int64
}

type ArtifactTotals struct {
	Slug string `json:"slug"`
	Totals
}

type FileViews struct {
	Path  string `json:"path"`
	Views int64  `json:"views"`
}

type Reader struct {
	Handle  string    `json:"handle"`
	Name    string    `json:"name,omitempty"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	Views   int64     `json:"views"`
}
