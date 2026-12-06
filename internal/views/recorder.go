package views

import (
	"context"
	"fmt"
	"hash/maphash"
	"net/http"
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
)

type RecorderOptions struct {
	Config
	// MaxPending caps the counts held between flushes; a view needing a new key past it is dropped.
	MaxPending int
	// MaxVisitors caps the visitors told apart in a day; past it a view counts, but not as a new visitor.
	MaxVisitors int
	Now         func() time.Time // default time.Now
	Telemetry   instrument.Providers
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

type dayCount struct{ views, visitors, member, link int64 }

type readerCount struct {
	first, last time.Time
	views       int64
}

type visitorKey struct {
	id   int64
	hash uint64
}

type pending struct {
	days    map[dayKey]*dayCount
	paths   map[pathKey]int64
	readers map[readerKey]*readerCount
	// instance is the new visitors of any page, by day.
	instance map[int64]int64
}

func newPending() pending {
	return pending{days: map[dayKey]*dayCount{}, paths: map[pathKey]int64{}, readers: map[readerKey]*readerCount{},
		instance: map[int64]int64{}}
}

func (p *pending) size() int { return len(p.days) + len(p.paths) + len(p.readers) + len(p.instance) }

// seen is a day's visitors told apart, at most max.
type seen[K comparable] map[K]struct{}

// add reports whether k is new and was kept.
func (s seen[K]) add(k K, max int) bool {
	if _, ok := s[k]; ok || len(s) >= max {
		return false
	}
	s[k] = struct{}{}
	return true
}

// Record never waits on anything but its own lock.
type Recorder struct {
	store       *store
	loc         *time.Location
	readers     bool
	maxPending  int
	maxVisitors int
	now         func() time.Time
	requests    metric.Int64Counter
	results     map[string][]metric.AddOption

	// flushing serialises Flush, so a failed batch is put back before the next is taken.
	flushing sync.Mutex

	mu sync.Mutex
	p  pending
	// day is the day (unix nanoseconds) the seed and the seen sets belong to; all reset daily so a
	// visitor's hash means nothing the next day.
	day     int64
	seed    maphash.Seed
	seen    seen[visitorKey]
	seenAny seen[uint64]
}

func NewRecorder(d *db.DB, o RecorderOptions) *Recorder {
	if o.MaxPending <= 0 {
		o.MaxPending = DefaultMaxPending
	}
	if o.MaxVisitors <= 0 {
		o.MaxVisitors = DefaultMaxVisitors
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	results := map[string][]metric.AddOption{}
	for _, r := range []string{resultCounted, resultDropped, string(NotPage), string(Prefetch), string(Bot)} {
		results[r] = []metric.AddOption{metric.WithAttributes(resultKey.String(r))}
	}
	return &Recorder{
		store: &store{db: d}, loc: o.Location(), readers: o.Readers, maxPending: o.MaxPending, maxVisitors: o.MaxVisitors, now: o.Now,
		requests: instrument.Handle(o.Telemetry.Meter(scope).Int64Counter("kazari.views.requests",
			metric.WithUnit("{request}"), metric.WithDescription("Requests for artifact pages by whether they counted as a view."))),
		results: results,
		p:       newPending(),
		seen:    seen[visitorKey]{},
		seenAny: seen[uint64]{},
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
	if !rec.add(h) {
		result = resultDropped
	}
	rec.requests.Add(r.Context(), 1, rec.results[result]...)
}

func (rec *Recorder) add(h Hit) bool {
	now := rec.now()
	day := Day(now, rec.loc).UnixNano()
	reader := rec.readers && h.Access.Via == gate.ViaMember && h.Access.Handle != ""

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if day != rec.day {
		rec.day = day
		rec.seed = maphash.MakeSeed()
		clear(rec.seen)
		clear(rec.seenAny)
	}

	dk := dayKey{h.ArtifactID, day}
	pk := pathKey{h.ArtifactID, day, h.Path}
	rk := readerKey{h.ArtifactID, h.Access.Handle}
	dc := rec.p.days[dk]
	_, hasPath := rec.p.paths[pk]
	var rc *readerCount
	if reader {
		rc = rec.p.readers[rk]
	}
	added := 0
	if dc == nil {
		added++
	}
	if !hasPath {
		added++
	}
	if reader && rc == nil {
		added++
	}
	_, hasDay := rec.p.instance[day]
	if !hasDay {
		added++
	}
	if rec.p.size()+added > rec.maxPending {
		return false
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
	if rec.seen.add(visitorKey{h.ArtifactID, hash}, rec.maxVisitors) {
		dc.visitors++
	}
	n := rec.p.instance[day]
	if rec.seenAny.add(hash, rec.maxVisitors) {
		n++
	}
	rec.p.instance[day] = n
	rec.p.paths[pk]++
	if reader {
		if rc == nil {
			rc = &readerCount{first: now}
			rec.p.readers[rk] = rc
		}
		rc.last = now
		rc.views++
	}
	return true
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
	for k, n := range old.paths {
		if _, ok := rec.p.paths[k]; !ok && rec.p.size() >= rec.maxPending {
			continue
		}
		rec.p.paths[k] += n
	}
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
	for day, n := range old.instance {
		if _, ok := rec.p.instance[day]; !ok && rec.p.size() >= rec.maxPending {
			continue
		}
		rec.p.instance[day] += n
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
	return b
}
