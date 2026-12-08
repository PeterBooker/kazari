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
	Version    int    // the version served
	Access     gate.Access
	// Referrer is the request's Referer; only its host is kept, with analytics.referrers on.
	Referrer string
	// IP and UA are hashed in memory, never stored.
	IP, UA string
}

// Day is the first instant of t's day in loc: midnight, or the hour the clocks
// skip to where a change of summer time falls at midnight.
func Day(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	for h := range 24 {
		start := time.Date(y, m, d, h, 0, 0, 0, loc)
		if sy, sm, sd := start.Date(); sy == y && sm == m && sd == d {
			return start
		}
	}
	return time.Date(y, m, d, 12, 0, 0, 0, loc)
}

// AddDays is the first instant of the day n days from t's, in t's location. It
// steps from noon, which every day has, as stepping from midnight may not.
func AddDays(t time.Time, n int) time.Time {
	y, m, d := t.Date()
	return Day(time.Date(y, m, d+n, 12, 0, 0, 0, t.Location()), t.Location())
}

type DayCount struct {
	ArtifactID  int64
	Day         time.Time
	Views       int64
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

// LinkCount names its share link by prefix; a prefix that no longer resolves is skipped.
type LinkCount struct {
	ArtifactID int64
	Day        time.Time
	Link       string
	Views      int64
}

type VersionCount struct {
	ArtifactID int64
	Day        time.Time
	Version    int
	Views      int64
}

type ReferrerCount struct {
	ArtifactID int64
	Day        time.Time
	Host       string
	Views      int64
}

// InstanceCount is a day's visitors of any page, each once.
type InstanceCount struct {
	Day      time.Time
	Visitors int64
}

// VisitorCount is the visitors of a day so far, each once: of a page, through one of its share links when
// Link names one by prefix, or of the instance when ArtifactID is zero. Sketch is the stored form of the
// sketch that counted them under the seed Seed; nil keeps the count alone.
type VisitorCount struct {
	ArtifactID int64
	Day        time.Time
	Link       string
	Visitors   int64
	Seed       int64
	Sketch     []byte
}

// Seed is the key visitors are hashed under for the window starting at Period. ID names it in the
// sketches, which hold nothing of the key.
type Seed struct {
	ID     int64
	Period time.Time
	Key    [seedKeySize]byte
}

// Batch is what a Flush writes. Its counts are added to what is stored, but for Visitors, which are a
// day's count so far and replace a lower one.
type Batch struct {
	Days      []DayCount
	Paths     []PathCount
	Readers   []ReaderCount
	Links     []LinkCount
	Versions  []VersionCount
	Referrers []ReferrerCount
	Visitors  []VisitorCount
	// Seed, when set, becomes the one seed stored.
	Seed *Seed
	// DropSketches, when set, deletes the sketches of the days before it.
	DropSketches time.Time
}

// Totals are counts summed over a range of days. Visitors is the sum of
// each day's visitors: one person on three days counts three times.
// A day's visitors are exact up to SketchExact a page, and an estimate past it.
type Totals struct {
	Views       int64 `json:"views"`
	Visitors    int64 `json:"visitors"`
	MemberViews int64 `json:"member_views"`
	LinkViews   int64 `json:"link_views"`
}

func (t Totals) add(o Totals) Totals {
	return Totals{Views: t.Views + o.Views, Visitors: t.Visitors + o.Visitors,
		MemberViews: t.MemberViews + o.MemberViews, LinkViews: t.LinkViews + o.LinkViews}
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

// LinkViews is a share link's views in a range, and the first and last day it was opened in it.
type LinkViews struct {
	Prefix   string
	Label    string
	Views    int64
	Visitors int64
	First    time.Time
	Last     time.Time
}

type VersionViews struct {
	Version int   `json:"version"`
	Views   int64 `json:"views"`
}

type ReferrerViews struct {
	Host  string `json:"host"`
	Views int64  `json:"views"`
}

type Reader struct {
	Handle  string    `json:"handle"`
	Name    string    `json:"name,omitempty"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	Views   int64     `json:"views"`
}
