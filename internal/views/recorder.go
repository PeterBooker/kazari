package views

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	DefaultMaxPending = 100_000
	// DefaultMaxSketchBytes holds the day's sketches of some thousand busy pages, or of half a million
	// quiet ones.
	DefaultMaxSketchBytes = 64 << 20
	// sketchOverhead is what a sketch is charged beside its own bytes, for the map entry that holds it.
	sketchOverhead = 128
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
	// MaxSketchBytes caps the memory of the day's sketches; past it a view counts, but not as a new
	// visitor where telling it apart would take more.
	MaxSketchBytes int
	Now            func() time.Time // default time.Now
	Telemetry      instrument.Providers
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

type dayCount struct{ views, member, link int64 }

type readerCount struct {
	first, last time.Time
	views       int64
}

// setKey names whose visitors a sketch counts: a page's, those through one of its share links, or with
// the zero key the instance's.
type setKey struct {
	id   int64
	link string
}

// visitorSet is the visitors of one day. It outlives its day in Recorder.dirty until a flush has written it.
type visitorSet struct {
	key  setKey
	day  int64
	seed int64
	sk   sketch
	// dirty is set while the set is in Recorder.dirty.
	dirty bool
	// carried is set once the set's day is over and its bytes are charged to the day after.
	carried bool
}

type pending struct {
	days      map[dayKey]*dayCount
	paths     map[pathKey]int64
	readers   map[readerKey]*readerCount
	links     map[linkKey]int64
	versions  map[versionKey]int64
	referrers map[referrerKey]int64
}

func newPending() pending {
	return pending{days: map[dayKey]*dayCount{}, paths: map[pathKey]int64{}, readers: map[readerKey]*readerCount{},
		links: map[linkKey]int64{}, versions: map[versionKey]int64{}, referrers: map[referrerKey]int64{}}
}

func (p *pending) size() int {
	return len(p.days) + len(p.paths) + len(p.readers) + len(p.links) + len(p.versions) + len(p.referrers)
}

// Forget deletes what tells visitors apart while analytics is off and nothing flushes: the seed, and
// with a window of a day the sketches. The counts stay.
func Forget(ctx context.Context, d *db.DB, c Config) error {
	var before time.Time
	if c.VisitorWindow != WindowMonth {
		// Every day there is: no day is counted while analytics is off.
		before = time.Unix(0, math.MaxInt64)
	}
	return (&store{db: d}).Forget(ctx, time.Time{}, before)
}

// Record never waits on anything but its own lock.
type Recorder struct {
	store      *store
	cfg        Config
	loc        *time.Location
	readers    bool
	referrers  bool
	base       string
	maxPending int
	maxSketch  int
	now        func() time.Time
	requests   metric.Int64Counter
	results    map[string][]metric.AddOption
	// uncounted is the views whose visitor was new but not told apart, a set being full.
	uncounted metric.Int64Counter

	// flushing serialises Flush, so a failed batch is put back before the next is taken.
	flushing sync.Mutex

	mu sync.Mutex
	p  pending
	// day is the day (unix nanoseconds) the sets and the hosts belong to; both start empty each day.
	day int64
	// seed hashes the visitors of its window, the day or the month of cfg.VisitorWindow, and is replaced
	// when the window ends, so a visitor's hash means nothing in the next. seedNew is set until a flush
	// has stored it.
	seed    Seed
	seeded  bool
	seedNew bool
	// hashing is seed for Record to hash under before it takes the lock; nil until there is one.
	hashing atomic.Pointer[Seed]
	// drop is set while a flush has yet to delete the sketches of the days before day, which a window
	// of a day does not keep.
	drop bool
	// pages, links and instance are the day's sets: of each page, of each share link, of the instance.
	pages    map[int64]*visitorSet
	links    map[setKey]*visitorSet
	instance *visitorSet
	// dirty are the sets changed since a flush wrote them, those of days past among them.
	dirty []*visitorSet
	// sketchBytes is what the day's sets and the carried sets of dirty hold, at most maxSketch.
	sketchBytes int
	hosts       map[referrerKey]string
	hostCount   map[dayKey]int
}

func NewRecorder(d *db.DB, o RecorderOptions) *Recorder {
	if o.MaxPending <= 0 {
		o.MaxPending = DefaultMaxPending
	}
	if o.MaxSketchBytes <= 0 {
		o.MaxSketchBytes = DefaultMaxSketchBytes
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	results := map[string][]metric.AddOption{}
	for _, r := range []string{resultCounted, resultDropped, string(NotPage), string(Prefetch), string(Bot)} {
		results[r] = []metric.AddOption{metric.WithAttributes(resultKey.String(r))}
	}
	return &Recorder{
		store: &store{db: d}, cfg: o.Config, loc: o.Location(), readers: o.Readers, referrers: o.Referrers, base: o.BaseDomain,
		maxPending: o.MaxPending, maxSketch: o.MaxSketchBytes, now: o.Now,
		requests: instrument.Handle(o.Telemetry.Meter(scope).Int64Counter("kazari.views.requests",
			metric.WithUnit("{request}"), metric.WithDescription("Requests for artifact pages by whether they counted as a view."))),
		results: results,
		uncounted: instrument.Handle(o.Telemetry.Meter(scope).Int64Counter("kazari.views.visitors.uncounted",
			metric.WithUnit("{view}"), metric.WithDescription("Views counted without their new visitor, the day's sketches being full."))),
		p:         newPending(),
		drop:      o.VisitorWindow != WindowMonth,
		pages:     map[int64]*visitorSet{},
		links:     map[setKey]*visitorSet{},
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

// Load takes up the day's count where the last run's flush left it: the window's seed and the day's
// sketches, when the window is still the one they were stored in. What a window that ended while the
// server was down left is deleted here, not at the first flush. Call it before the first Record.
func (rec *Recorder) Load(ctx context.Context) error {
	day := Day(rec.now(), rec.loc)
	period := rec.cfg.Period(day, rec.loc)
	var before time.Time
	if rec.cfg.VisitorWindow != WindowMonth {
		before = day
	}
	if err := rec.store.Forget(ctx, period, before); err != nil {
		return err
	}
	seed, err := rec.store.LoadSeed(ctx, period)
	if err != nil || seed == nil {
		return err
	}
	stored, err := rec.store.DaySketches(ctx, day, seed.ID)
	if err != nil {
		return err
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.day != 0 {
		return nil
	}
	rec.day, rec.seed, rec.seeded = day.UnixNano(), *seed, true
	rec.hashing.Store(seed)
	for _, v := range stored {
		sk, err := decodeSketch(v.Sketch)
		if err != nil {
			continue
		}
		k := setKey{v.ArtifactID, v.Link}
		rec.keep(&visitorSet{key: k, day: rec.day, seed: seed.ID, sk: sk})
		rec.sketchBytes += sketchOverhead + sk.size()
	}
	return nil
}

// roll moves to now's day and returns it: the sets start empty, and a window that ended takes its seed
// with it. Called with mu held.
func (rec *Recorder) roll(now time.Time) int64 {
	// The day only moves forward: a clock read late must not reset the sets of the day after.
	day := max(Day(now, rec.loc).UnixNano(), rec.day)
	if day == rec.day {
		return day
	}
	rec.day = day
	rec.pages, rec.links, rec.instance = map[int64]*visitorSet{}, map[setKey]*visitorSet{}, nil
	rec.sketchBytes = 0
	for _, e := range rec.dirty {
		e.carried = true
		rec.sketchBytes += sketchOverhead + e.sk.size()
	}
	clear(rec.hosts)
	clear(rec.hostCount)
	rec.drop = rec.cfg.VisitorWindow != WindowMonth
	if period := rec.cfg.Period(time.Unix(0, day), rec.loc); !rec.seeded || !period.Equal(rec.seed.Period) {
		rec.seed = newSeed(period)
		rec.seeded, rec.seedNew = true, true
		rec.hashing.Store(new(rec.seed))
	}
	return day
}

func newSeed(period time.Time) Seed {
	s := Seed{Period: period}
	var id [8]byte
	// crypto/rand does not fail.
	_, _ = rand.Read(s.Key[:])
	_, _ = rand.Read(id[:])
	s.ID = int64(binary.LittleEndian.Uint64(id[:]) >> 1)
	return s
}

// keep makes e the day's set of its key. Called with mu held.
func (rec *Recorder) keep(e *visitorSet) {
	switch {
	case e.key == setKey{}:
		rec.instance = e
	case e.key.link == "":
		rec.pages[e.key.id] = e
	default:
		rec.links[e.key] = e
	}
}

// newSet starts k's set of the day, or returns nil, the sketches being full. Called with mu held.
func (rec *Recorder) newSet(k setKey) *visitorSet {
	if rec.maxSketch-rec.sketchBytes < sketchOverhead+4 {
		return nil
	}
	// A copy, so the set does not pin the request's credential.
	k.link = strings.Clone(k.link)
	e := &visitorSet{key: k, day: rec.day, seed: rec.seed.ID}
	rec.keep(e)
	rec.sketchBytes += sketchOverhead
	return e
}

// visit adds the visitor to e, a set of the day or nil where newSet had no room, and reports whether the
// visitor was left out, the sketches being full. Called with mu held.
func (rec *Recorder) visit(e *visitorSet, hash uint64) (full bool) {
	if e == nil {
		return true
	}
	changed, grew, full := e.sk.add(hash, rec.maxSketch-rec.sketchBytes)
	rec.sketchBytes += grew
	if changed && !e.dirty {
		e.dirty = true
		rec.dirty = append(rec.dirty, e)
	}
	return full
}

// add reports whether the view was counted, and whether its visitor was new to a sketch that is full.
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

	// Hashed ahead of the lock, which every view waits for; again under it where the window just ended.
	var hash uint64
	seed := rec.hashing.Load()
	if seed != nil {
		hash = siphash(&seed.Key, h.IP, h.UA)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	now := rec.now()
	day := rec.roll(now)
	if seed == nil || seed.ID != rec.seed.ID {
		hash = siphash(&rec.seed.Key, h.IP, h.UA)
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
	_, hasLink := rec.p.links[lk]
	_, hasPath := rec.p.paths[pk]
	_, hasVersion := rec.p.versions[vk]
	_, hasHost := rec.p.referrers[fk]
	added := one(dc == nil) + one(!hasPath) + one(h.Version > 0 && !hasVersion) +
		one(reader && rc == nil) + one(link != "" && !hasLink) + one(host != "" && !hasHost)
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
	page := rec.pages[h.ArtifactID]
	if page == nil {
		page = rec.newSet(setKey{id: h.ArtifactID})
	}
	full = rec.visit(page, hash)
	if rec.instance == nil {
		rec.instance = rec.newSet(setKey{})
	}
	full = rec.visit(rec.instance, hash) || full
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
		rec.p.links[lk]++
		through := rec.links[setKey{h.ArtifactID, link}]
		if through == nil {
			through = rec.newSet(setKey{h.ArtifactID, link})
		}
		full = rec.visit(through, hash) || full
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

// Flush keeps the counts for the next Flush when the write fails, within MaxPending, and the sets it
// did not write.
func (rec *Recorder) Flush(ctx context.Context) error {
	rec.flushing.Lock()
	defer rec.flushing.Unlock()

	rec.mu.Lock()
	today := rec.roll(rec.now())
	p := rec.p
	rec.p = newPending()
	taken := rec.dirty
	rec.dirty = nil
	// The sets are copied here and counted after, so a view waits for a copy at most.
	visitors := make([]VisitorCount, len(taken))
	sketches := make([]sketch, len(taken))
	for i, e := range taken {
		e.dirty = false
		visitors[i] = VisitorCount{ArtifactID: e.key.id, Day: time.Unix(0, e.day).UTC(), Link: e.key.link, Seed: e.seed}
		sketches[i] = sketch{sparse: slices.Clone(e.sk.sparse), dense: slices.Clone(e.sk.dense)}
	}
	var seed *Seed
	if rec.seedNew {
		seed = new(rec.seed)
	}
	drop := rec.drop
	rec.mu.Unlock()
	if p.size() == 0 && len(taken) == 0 && seed == nil && !drop {
		return nil
	}

	b := p.batch()
	for i := range visitors {
		v := &visitors[i]
		v.Visitors = sketches[i].count()
		// A day that is over keeps its sketch only where sketches are kept.
		if !drop || v.Day.UnixNano() == today {
			v.Sketch = sketches[i].encode()
		}
	}
	b.Visitors, b.Seed = visitors, seed
	if drop {
		b.DropSketches = time.Unix(0, today).UTC()
	}
	err := rec.store.AddViews(ctx, b)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if err != nil {
		rec.restore(p)
		for _, e := range taken {
			if e.day != rec.day && !e.carried {
				e.carried = true
				rec.sketchBytes += sketchOverhead + e.sk.size()
			}
			if !e.dirty {
				e.dirty = true
				rec.dirty = append(rec.dirty, e)
			}
		}
		return fmt.Errorf("views: flush: %w", err)
	}
	for _, e := range taken {
		// A set of a day past is gone with this flush, unless a view before midnight changed it since.
		if e.carried && !e.dirty {
			rec.sketchBytes -= sketchOverhead + e.sk.size()
			e.carried = false
		}
	}
	if seed != nil && seed.ID == rec.seed.ID {
		rec.seedNew = false
	}
	if drop && today == rec.day {
		rec.drop = false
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
	restoreCounts(rec, rec.p.versions, old.versions)
	restoreCounts(rec, rec.p.referrers, old.referrers)
	restoreCounts(rec, rec.p.links, old.links)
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
			Views: c.views, MemberViews: c.member, LinkViews: c.link})
	}
	for k, n := range p.paths {
		b.Paths = append(b.Paths, PathCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(), Path: k.path, Views: n})
	}
	for k, c := range p.readers {
		b.Readers = append(b.Readers, ReaderCount{ArtifactID: k.id, Handle: k.handle, FirstAt: c.first, LastAt: c.last, Views: c.views})
	}
	for k, n := range p.links {
		b.Links = append(b.Links, LinkCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(), Link: k.link, Views: n})
	}
	for k, n := range p.versions {
		b.Versions = append(b.Versions, VersionCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(), Version: k.version, Views: n})
	}
	for k, n := range p.referrers {
		b.Referrers = append(b.Referrers, ReferrerCount{ArtifactID: k.id, Day: time.Unix(0, k.day).UTC(), Host: k.host, Views: n})
	}
	return b
}
