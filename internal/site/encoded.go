package site

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/singleflight"

	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/lru"
)

// DefaultCompressionCache is the default Options.CompressionCache.
const DefaultCompressionCache = 64 << 20

// A coding is a content coding the site sends. codings lists them in the
// order the site prefers them among those a client weighs the same.
type coding struct {
	name   string
	encode func(src []byte) ([]byte, error)
}

var codings = []*coding{
	{name: "br", encode: encodeBrotli},
	{name: "zstd", encode: encodeZstd},
	{name: "gzip", encode: encodeGzip},
}

// brotliLevel is quick enough to compress on demand and still smaller than
// gzip; the best level takes seconds for a large file.
const brotliLevel = 5

var brotliWriters sync.Pool

func encodeBrotli(src []byte) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(len(src) / 4)
	bw, _ := brotliWriters.Get().(*brotli.Writer)
	if bw == nil {
		bw = brotli.NewWriterLevel(&buf, brotliLevel)
	} else {
		bw.Reset(&buf)
	}
	defer func() {
		bw.Reset(io.Discard)
		brotliWriters.Put(bw)
	}()
	if _, err := bw.Write(src); err != nil {
		return nil, err
	}
	if err := bw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// zstdWindow is the largest window a browser accepts over HTTP (RFC 8878
// section 7.2, RFC 9659): a frame that needs more is refused.
const zstdWindow = 8 << 20

// zstdEncoder is shared, as EncodeAll is safe for concurrent use, and made
// on first use, so an instance with compression off allocates nothing.
var zstdEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithWindowSize(zstdWindow))
})

func encodeZstd(src []byte) ([]byte, error) {
	enc, err := zstdEncoder()
	if err != nil {
		return nil, err
	}
	return enc.EncodeAll(src, make([]byte, 0, len(src)/4)), nil
}

// gzipLevel is the default ratio: a file is compressed once while it stays
// cached, not on every request.
const gzipLevel = gzip.DefaultCompression

var gzipWriters sync.Pool

func encodeGzip(src []byte) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(len(src) / 3)
	gz, _ := gzipWriters.Get().(*gzip.Writer)
	if gz == nil {
		// The level is a valid constant, so this cannot fail.
		gz, _ = gzip.NewWriterLevel(&buf, gzipLevel)
	} else {
		gz.Reset(&buf)
	}
	defer func() {
		gz.Reset(io.Discard)
		gzipWriters.Put(gz)
	}()
	if _, err := gz.Write(src); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// errBusy is a compression refused because every slot is taken.
var errBusy = errors.New("site: every compression slot is taken")

// encodedKey names a cached representation: a source's key, and the coding
// it is in or renderedCoding.
type encodedKey struct {
	hash   string
	coding string
}

// renderedCoding marks, in the cache, bytes made from a blob and not yet
// encoded; no content coding has this name.
const renderedCoding = "rendered"

// rendered returns the bytes make gives for key, kept beside the encoded
// representations, and made once however many requests ask together.
func (c *compressor) rendered(ctx context.Context, key string, make func(context.Context) ([]byte, error)) ([]byte, error) {
	k := encodedKey{key, renderedCoding}
	if b, ok := c.cache.Get(k); ok {
		return b, nil
	}
	v, err, _ := c.flight.Do(key+" "+renderedCoding, func() (any, error) {
		if b, ok := c.cache.Get(k); ok {
			return b, nil
		}
		b, err := make(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		if n := c.cache.Add(k, b, int64(len(b))+entryOverhead); n > 0 {
			c.evictions.Add(ctx, int64(n))
		}
		return b, nil
	})
	if err != nil {
		return nil, err
	}
	b, _ := v.([]byte)
	return b, nil
}

// entryOverhead estimates what an entry holds beside its bytes: the key and
// the cache's bookkeeping.
const entryOverhead = 192

// compressor keeps files' encoded representations in memory. A miss is
// compressed once however many requests ask for it together, by one of a
// fixed number of slots; when all are taken a request does not wait.
type compressor struct {
	blobs  blob.Store
	cache  *lru.Cache[encodedKey, []byte]
	flight singleflight.Group
	slots  chan struct{}

	lookups      metric.Int64Counter
	hit, miss    metric.AddOption
	evictions    metric.Int64Counter
	compressions metric.Int64Counter
	byCoding     map[string]metric.AddOption
	busy         metric.Int64Counter
}

// Attribute keys of the compression metrics.
const (
	cacheResultKey = attribute.Key("kazari.compression.cache.result")
	codingKey      = attribute.Key("kazari.compression.coding")
)

func newCompressor(blobs blob.Store, budget int64, slots int, tel instrument.Providers) *compressor {
	if slots <= 0 {
		slots = runtime.GOMAXPROCS(0)
	}
	m := tel.Meter(scope)
	c := &compressor{
		blobs: blobs,
		cache: lru.New[encodedKey, []byte](0, budget),
		slots: make(chan struct{}, slots),
		lookups: instrument.Handle(m.Int64Counter("kazari.site.compression.cache.lookups",
			metric.WithDescription("Lookups of a file's encoded representation in memory, by whether it was there."),
			metric.WithUnit("{lookup}"))),
		hit:  metric.WithAttributes(cacheResultKey.String("hit")),
		miss: metric.WithAttributes(cacheResultKey.String("miss")),
		evictions: instrument.Handle(m.Int64Counter("kazari.site.compression.cache.evictions",
			metric.WithDescription("Encoded representations pushed out of memory to keep within its budget."),
			metric.WithUnit("{entry}"))),
		compressions: instrument.Handle(m.Int64Counter("kazari.site.compressions",
			metric.WithDescription("Files compressed, by content coding."),
			metric.WithUnit("{compression}"))),
		byCoding: map[string]metric.AddOption{},
		busy: instrument.Handle(m.Int64Counter("kazari.site.compression.busy",
			metric.WithDescription("Responses sent as stored because every compression slot was taken."),
			metric.WithUnit("{response}"))),
	}
	for _, cd := range codings {
		c.byCoding[cd.name] = metric.WithAttributes(codingKey.String(cd.name))
	}
	usage := instrument.Handle(m.Int64ObservableUpDownCounter("kazari.site.compression.cache.usage",
		metric.WithDescription("Bytes of encoded representations held in memory."), metric.WithUnit("By")))
	_ = instrument.Handle(m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		_, n := c.cache.Size()
		o.ObserveInt64(usage, n)
		return nil
	}, usage))
	return c
}

func (c *compressor) cached(key string) func(*coding) bool {
	return func(cd *coding) bool { return c.cache.Contains(encodedKey{key, cd.name}) }
}

// encoded returns src in cd, compressing it on a miss. A compression
// runs to the end even if the request that started it goes away, since
// the requests that joined it, and the next ones, want it too. errBusy
// means no slot was free.
func (c *compressor) encoded(ctx context.Context, src source, cd *coding) ([]byte, error) {
	key := encodedKey{src.key, cd.name}
	if b, ok := c.cache.Get(key); ok {
		c.lookups.Add(ctx, 1, c.hit)
		return b, nil
	}
	c.lookups.Add(ctx, 1, c.miss)
	v, err, _ := c.flight.Do(src.key+" "+cd.name, func() (any, error) {
		// A compression that ended just before this one began cached it.
		if b, ok := c.cache.Get(key); ok {
			return b, nil
		}
		select {
		case c.slots <- struct{}{}:
		default:
			return nil, errBusy
		}
		defer func() { <-c.slots }()
		b, err := c.compress(context.WithoutCancel(ctx), src, cd)
		if err != nil {
			return nil, err
		}
		c.compressions.Add(ctx, 1, c.byCoding[cd.name])
		if n := c.cache.Add(key, b, int64(len(b))+entryOverhead); n > 0 {
			c.evictions.Add(ctx, int64(n))
		}
		return b, nil
	})
	if err != nil {
		return nil, err
	}
	b, _ := v.([]byte)
	return b, nil
}

// anyCached returns the first coding acc accepts that is cached under key,
// with its bytes; nil when there is none.
func (c *compressor) anyCached(ctx context.Context, acc acceptance, key string) (*coding, []byte) {
	for _, cd := range codings {
		if acc.of(cd.name) <= 0 {
			continue
		}
		if b, ok := c.cache.Get(encodedKey{key, cd.name}); ok {
			c.lookups.Add(ctx, 1, c.hit)
			return cd, b
		}
	}
	return nil, nil
}

func (c *compressor) compress(ctx context.Context, src source, cd *coding) ([]byte, error) {
	if src.body != nil {
		return cd.encode(src.body)
	}
	rc, err := c.blobs.Open(ctx, src.tag)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	stored, err := io.ReadAll(io.LimitReader(rc, maxCompressSize+1))
	if err != nil {
		return nil, err
	}
	if len(stored) > maxCompressSize {
		return nil, fmt.Errorf("site: blob %s is over %d bytes", src.tag, maxCompressSize)
	}
	return cd.encode(stored)
}
