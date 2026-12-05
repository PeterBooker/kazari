package instrument

import (
	"context"
	"sync"
	"time"
)

// Census settings: Prometheus scrapes every few seconds, OTLP pushes every minute, so a database value is reused for CensusTTL and a slow query gives up after CensusTimeout.
const (
	CensusTTL     = 30 * time.Second
	CensusTimeout = 5 * time.Second
)

type Cached[T any] struct {
	load    func(context.Context) (T, error)
	ttl     time.Duration
	timeout time.Duration
	now     func() time.Time

	mu    sync.Mutex
	value T
	at    time.Time
	ok    bool
}

func NewCached[T any](ttl, timeout time.Duration, now func() time.Time, load func(context.Context) (T, error)) *Cached[T] {
	if now == nil {
		now = time.Now
	}
	return &Cached[T]{load: load, ttl: ttl, timeout: timeout, now: now}
}

// Get reloads once ttl has passed; a failed load keeps nothing, so the next call retries.
func (c *Cached[T]) Get(ctx context.Context) (T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok && c.now().Sub(c.at) < c.ttl {
		return c.value, nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	v, err := c.load(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	c.value, c.at, c.ok = v, c.now(), true
	return v, nil
}
