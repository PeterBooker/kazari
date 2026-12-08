package views

import (
	"context"
	"fmt"
	"hash/maphash"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/instrument"
)

const scope = "github.com/PeterBooker/kazari/internal/views"

const resultKey = attribute.Key("kazari.views.result")

const (
	resultCounted = "counted"
	resultDropped = "dropped"
)

const (
	DefaultMaxPending  = 100_000
	DefaultMaxVisitors = 200_000
	// DefaultMaxPageVisitors keeps one busy page from filling the day's visitors for every other.
	DefaultMaxPageVisitors = 50_000
	// MaxReferrers bounds the hosts kept for one page a day: the Referer header is the one key a client
	// chooses freely. Past it a new host is not kept, but the view counts.
	MaxReferrers = 50
)

type RecorderOptions struct {
	Config
	// BaseDomain's pages, and the apex, are no page's referrer.
	BaseDomain string
	// MaxPending caps the counts held between flushes; a view needing a new key past it is dropped.
	MaxPending int
	// MaxVisitors caps the visitors told apart in a day, in each of the sets; past it a view counts, but
	// not as a new visitor.
	MaxVisitors int
	// MaxPageVisitors caps the visitors of one page told apart in a day, within MaxVisitors.
	MaxPageVisitors int
	Now             func() time.Time // default time.Now
	Telemetry       instrument.Providers
}

type dayKey struct{ id, day int64 }

type pathKey struct {
	id, day int64
	path    string
}

type readerKey struct {
	id     int64
	handle string
}

// linkKey names a share link by its prefix, which the flush resolves.
type linkKey struct {
	id, day int64
	link    string
}

type versionKey struct {
	id, day int64
	version int
}

type referrerKey struct {
	id, day int64
	host    string
}

type dayCount struct{ views, visitors, member, link int64 }

type readerCount struct {
	first, last time.Time
	views       int64
}

type linkCount struct{ views, visitors int64 }

type visitorKey struct {
	id   int64
	hash uint64
}

type linkVisitorKey struct {
	id   int64
	link string
	hash uint64
}

type pending struct {
	days      map[dayKey]*dayCount
	paths     map[pathKey]int64
	readers   map[readerKey]*readerCount
	links     map[linkKey]*linkCount
	versions  map[versionKey]int64
	referrers map[referrerKey]int64
	// instance is the new visitors of any page, by day.
	instance map[int64]int64
}

func newPending() pending {
	return pending{days: map[dayKey]*dayCount{}, paths: map[pathKey]int64{}, readers: map[readerKey]*readerCount{},
		links: map[linkKey]*linkCount{}, versions: map[versionKey]int64{}, referrers: map[referrerKey]int64{},
		instance: map[int64]int64{}}
}

func (p *pending) size() int {
	return len(p.days) + len(p.paths) + len(p.readers) + len(p.links) + len(p.versions) + len(p.referrers) + len(p.instance)
}

// seen is a day's visitors told apart, at most max.
type seen[K comparable] map[K]struct{}

// add reports whether k is new and was kept, or new and left out because the set is full.
func (s seen[K]) add(k K, max int) (kept, full bool) {
	if _, ok := s[k]; ok {
		return false, false
	}
	if len(s) >= max {
		return false, true
	}
	s[k] = struct{}{}
	return true, false
}

// Record never waits on anything but its own lock.
type Recorder struct {
	store       *store
	loc         *time.Location
	readers     bool
	referrers   bool
	base        string
	maxPending  int
	maxVisitors int
	maxPage     int
	now         func() time.Time
	requests    metric.Int64Counter
	results     map[string][]metric.AddOption
	// uncounted is the views whose visitor was new but not told apart, a set being full.
	uncounted metric.Int64Counter

	// flushing serialises Flush, so a failed batch is put back before the next is taken.
	flushing sync.Mutex

	mu sync.Mutex
	p  pending
	// day is the day (unix nanoseconds) the seed, the seen sets and the hosts belong to; all reset daily
	// so a visitor's hash means nothing the next day.
	day      int64
	seed     maphash.Seed
	seen     seen[visitorKey]
	seenAny  seen[uint64]
	seenLink seen[linkVisitorKey]
	// pageSeen is how many of seen's visitors are each page's.
	pageSeen  map[int64]int
	hosts     map[referrerKey]string
	hostCount map[dayKey]int
}

func NewRecorder(d *db.DB, o RecorderOptions) *Recorder {
	if o.MaxPending <= 0 {
		o.MaxPending = DefaultMaxPending
	}
	if o.MaxVisitors <= 0 {
		o.MaxVisitors = DefaultMaxVisitors
	}
	if o.MaxPageVisitors <= 0 {
		o.MaxPageVisitors = DefaultMaxPageVisitors
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	results := map[string][]metric.AddOption{}
	for _, r := range []string{resultCounted, resultDropped, string(NotPage), string(Prefetch), string(Bot)} {
		results[r] = []metric.AddOption{metric.WithAttributes(resultKey.String(r))}
	}
	return &Recorder{
		store: &store{db: d}, loc: o.Location(), readers: o.Readers, referrers: o.Referrers, base: o.BaseDomain,
		maxPending: o.MaxPending, maxVisitors: o.MaxVisitors, maxPage: o.MaxPageVisitors, now: o.Now,
		requests: instrument.Handle(o.Telemetry.Meter(scope).Int64Counter("kazari.views.requests",
			metric.WithUnit("{request}"), metric.WithDescription("Requests for artifact pages by whether they counted as a view."))),
		results: results,
		uncounted: instrument.Handle(o.Telemetry.Meter(scope).Int64Counter("kazari.views.visitors.uncounted",
			metric.WithUnit("{view}"), metric.WithDescription("Views counted without their new visitor, the day's visitors being full."))),
		p:         newPending(),
		seen:      seen[visitorKey]{},
		seenAny:   seen[uint64]{},
		seenLink:  seen[linkVisitorKey]{},
		pageSeen:  map[int64]int{},
		hosts:     map[referrerKey]string{},
		hostCount: map[dayKey]int{},
	}
}

func (rec *Recorder) Record(r *http.Request, h Hit) {
	reason := Classify(r)
	// A key is a tool's, whatever browser the tool drives.
	if reason == Counted && h.Access.Via == gate.ViaKey {
		reason = Bot
	}
	if reason != Counted {
		rec.requests.Add(r.Context(), 1, rec.results[string(reason)]...)
		return
	}
	result := resultCounted
	ok, full := rec.add(h)
	if !ok {
		result = resultDropped
	}
	rec.requests.Add(r.Context(), 1, rec.results[result]...)
	if full {
		rec.uncounted.Add(r.Context(), 1)
	}
}

// add reports whether the view was counted, and whether its visitor was new to a set that is full.
func (rec *Recorder) add(h Hit) (ok, full bool) {
	reader := rec.readers && h.Access.Via == gate.ViaMember && h.Access.Handle != ""
	link := ""
	if h.Access.Via == gate.ViaShareLink {
		link = h.Access.Link
	}
	host := ""
	if rec.referrers && h.Referrer != "" {
		host = ReferrerHost(h.Referrer, rec.base)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	now := rec.now()
	// The day only moves forward: a clock read late must not reset the sets of the day after.
	day := max(Day(now, rec.loc).UnixNano(), rec.day)
	if day != rec.day {
		rec.day = day
		rec.seed = maphash.MakeSeed()
		clear(rec.seen)
		clear(rec.seenAny)
		clear(rec.seenLink)
		clear(rec.pageSeen)
		clear(rec.hosts)
		clear(rec.hostCount)
	}

	dk := dayKey{h.ArtifactID, day}
	pk := pathKey{h.ArtifactID, day, h.Path}
	rk := readerKey{h.ArtifactID, h.Access.Handle}
	lk := linkKey{h.ArtifactID, day, link}
	vk := versionKey{h.ArtifactID, day, h.Version}
	if host != "" {
		host = rec.keepHost(referrerKey{h.ArtifactID, day, host}, dk)
	}
	fk := referrerKey{h.ArtifactID, day, host}

	dc := rec.p.days[dk]
	var rc *readerCount
	if reader {
		rc = rec.p.readers[rk]
	}
	var lc *linkCount
	if link != "" {
		lc = rec.p.links[lk]
	}
	_, hasPath := rec.p.paths[pk]
	_, hasDay := rec.p.instance[day]
	_, hasVersion := rec.p.versions[vk]
	_, hasHost := rec.p.referrers[fk]
	added := one(dc == nil) + one(!hasPath) + one(!hasDay) + one(h.Version > 0 && !hasVersion) +
		one(reader && rc == nil) + one(link != "" && lc == nil) + one(host != "" && !hasHost)
	if rec.p.size()+added > rec.maxPending {
		return false, false
	}

	if dc == nil {
		dc = &dayCount{}
		rec.p.days[dk] = dc
	}
	dc.views++
	switch h.Access.Via {
	case gate.ViaMember:
		dc.member++
	case gate.ViaShareLink:
		dc.link++
	}
	hash := rec.visitor(h)
	// A page at its own limit leaves the set as it is, as a full set does.
	limit := rec.maxVisitors
	if rec.pageSeen[h.ArtifactID] >= rec.maxPage {
		limit = 0
	}
	kept, full := rec.seen.add(visitorKey{h.ArtifactID, hash}, limit)
	if kept {
		dc.visitors++
		rec.pageSeen[h.ArtifactID]++
	}
	n := rec.p.instance[day]
	kept, over := rec.seenAny.add(hash, rec.maxVisitors)
	if kept {
		n++
	}
	full = full || over
	rec.p.instance[day] = n
	rec.p.paths[pk]++
	if h.Version > 0 {
		rec.p.versions[vk]++
	}
	if reader {
		if rc == nil {
			rc = &readerCount{first: now}
			rec.p.readers[rk] = rc
		}
		rc.last = now
		rc.views++
	}
	if link != "" {
		if lc == nil {
			lc = &linkCount{}
			rec.p.links[lk] = lc
		}
		lc.views++
		kept, over := rec.seenLink.add(linkVisitorKey{h.ArtifactID, link, hash}, rec.maxVisitors)
		if kept {
			lc.visitors++
		}
		full = full || over
	}
	if host != "" {
		rec.p.referrers[fk]++
	}
	return true, full
}

// keepHost returns the host the page's hosts that day hold for k, a copy that does not pin the request's
// header, or "" when they are full. Called with mu held.
func (rec *Recorder) keepHost(k referrerKey, dk dayKey) string {
	if host, ok := rec.hosts[k]; ok {
		return host
	}
	if rec.hostCount[dk] >= MaxReferrers {
		return ""
	}
	host := strings.Clone(k.host)
	rec.hosts[k] = host
	rec.hostCount[dk]++
	return host
}

func one(b bool) int {
	if b {
		return 1
	}
	return 0
}

// visitor hashes who h came from under the day's seed. Called with mu held.
func (rec *Recorder) visitor(h Hit) uint64 {
	var hash maphash.Hash
	hash.SetSeed(rec.seed)
	_, _ = hash.WriteString(h.IP)
	_ = hash.WriteByte(0)
	_, _ = hash.WriteString(h.UA)
	return hash.Sum64()
}

// Flush keeps the counts for the next Flush when the write fails, within MaxPending.
func (rec *Recorder) Flush(ctx context.Context) error {
	rec.flushing.Lock()
	defer rec.flushing.Unlock()

	rec.mu.Lock()
	p := rec.p
	rec.p = newPending()
	rec.mu.Unlock()
	if p.size() == 0 {
		return nil
	}
	if err := rec.store.AddViews(ctx, p.batch()); err != nil {
		rec.mu.Lock()
		rec.restore(p)
		rec.mu.Unlock()
		return fmt.Errorf("views: flush: %w", err)
	}
	return nil
}

// Called with mu held.
func (rec *Recorder) restore(old pending) {
	for k, c := range old.days {
		cur := rec.p.days[k]
		if cur == nil {
			if rec.p.size() >= rec.maxPending {
				continue
			}
			rec.p.days[k] = c
			continue
		}
		cur.views += c.views
		cur.visitors += c.visitors
		cur.member += c.member
		cur.link += c.link
	}
	restoreCounts(rec, rec.p.paths, old.paths)
	for k, c := range old.readers {
		cur := rec.p.readers[k]
		if cur == nil {
			if rec.p.size() >= rec.maxPending {
				continue
			}
			rec.p.readers[k] = c
			continue
		}
		cur.first = c.first
		cur.views += c.views
	}
	restoreCounts(rec, rec.p.instance, old.instance)
	restoreCounts(rec, rec.p.versions, old.versions)
	restoreCounts(rec, rec.p.referrers, old.referrers)
	for k, c := range old.links {
		cur := rec.p.links[k]
		if cur == nil {
			if rec.p.size() >= rec.maxPending {
				continue
			}
			rec.p.links[k] = c
			continue
		}
		cur.views += c.views
		cur.visitors += c.visitors
	}
}

// restoreCounts adds old into cur, keeping to MaxPending. Called with mu held.
func restoreCounts[K comparable](rec *Recorder, cur, old map[K]int64) {
	for k, n := range old {
		if _, ok := cur[k]; !ok && rec.p.size() >= rec.maxPending {
			continue
		}
		cur[k] += n
	}
}

func (p pending) batch() Batch {
	var b Batch
	for k, c := range p.days {
		b.Days = append(b.Days, DayCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(),
			Views: c.views, Visitors: c.visitors, MemberViews: c.member, LinkViews: c.link})
	}
	for k, n := range p.paths {
		b.Paths = append(b.Paths, PathCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(), Path: k.path, Views: n})
	}
	for k, c := range p.readers {
		b.Readers = append(b.Readers, ReaderCount{ArtifactID: k.id, Handle: k.handle, FirstAt: c.first, LastAt: c.last, Views: c.views})
	}
	for day, n := range p.instance {
		b.Instance = append(b.Instance, InstanceCount{Day: time.Unix(0, day).UTC(), Visitors: n})
	}
	for k, c := range p.links {
		b.Links = append(b.Links, LinkCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(), Link: k.link, Views: c.views, Visitors: c.visitors})
	}
	for k, n := range p.versions {
		b.Versions = append(b.Versions, VersionCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(), Version: k.version, Views: n})
	}
	for k, n := range p.referrers {
		b.Referrers = append(b.Referrers, ReferrerCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(), Host: k.host, Views: n})
	}
	return b
}
