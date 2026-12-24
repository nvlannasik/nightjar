package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// ttlCache keeps successful loads for ttl and lets one caller per key load at a time: the rest wait for it
// instead of each hitting Postgres. A failure is never kept, and a waiter that gives up (its ctx ends) leaves
// the load running for the others.
type ttlCache[K comparable, V any] struct {
	ttl    time.Duration
	budget time.Duration // what one load may take
	// shareFailure gives a waiter the loader's failure instead of loading again: a request that waited behind
	// a hung read has no time left for a second one, and the reason is the same.
	shareFailure bool
	// maxEntries bounds the kept entries when a caller chooses the key (0: no bound); past it the expired go, then the oldest.
	maxEntries int
	now        func() time.Time
	mu         sync.Mutex
	entries    map[K]cacheEntry[V]
	flights    map[K]*flight[V]
}

type cacheEntry[V any] struct {
	v  V
	at time.Time
}

type flight[V any] struct {
	done    chan struct{}
	waiters atomic.Int32 // callers queued behind the loader; a test reads it
	v       V
	err     error
}

func newTTLCache[K comparable, V any](ttl time.Duration, now func() time.Time, budget time.Duration) *ttlCache[K, V] {
	return &ttlCache[K, V]{ttl: ttl, budget: budget, now: now, entries: map[K]cacheEntry[V]{}, flights: map[K]*flight[V]{}}
}

// bounded keeps at most n entries.
func (c *ttlCache[K, V]) bounded(n int) *ttlCache[K, V] {
	c.maxEntries = n
	return c
}

// trim drops entries past maxEntries, expired ones first and then the oldest. The caller holds mu.
func (c *ttlCache[K, V]) trim() {
	for len(c.entries) > c.maxEntries && c.maxEntries > 0 {
		var oldest K
		var at time.Time
		first := true
		for k, e := range c.entries {
			if c.now().Sub(e.at) >= c.ttl {
				delete(c.entries, k)
			} else if first || e.at.Before(at) {
				oldest, at, first = k, e.at, false
			}
		}
		if len(c.entries) > c.maxEntries && !first {
			delete(c.entries, oldest)
		}
	}
}

func (c *ttlCache[K, V]) get(ctx context.Context, key K, load func(context.Context) (V, error)) (V, error) {
	for {
		c.mu.Lock()
		if e, ok := c.entries[key]; ok && c.now().Sub(e.at) < c.ttl {
			c.mu.Unlock()
			return e.v, nil
		}
		if f, ok := c.flights[key]; ok {
			f.waiters.Add(1)
			c.mu.Unlock()
			select {
			case <-f.done:
				if f.err == nil {
					return f.v, nil
				}
				if c.shareFailure {
					var zero V
					return zero, f.err
				}
				continue // the loader failed: the next waiter loads
			case <-ctx.Done():
				var zero V
				return zero, ctx.Err()
			}
		}
		f := &flight[V]{done: make(chan struct{})}
		c.flights[key] = f
		c.mu.Unlock()

		c.run(ctx, key, f, load)
		return f.v, f.err
	}
}

var errLoadPanicked = errors.New("cache: load panicked")

// run loads for f and always finishes the flight, even on a panic (which keeps going up to the recover
// middleware): a panicking load stores nothing and wakes the waiters, the next of which loads. The load runs
// detached from the first caller's ctx, so a client that disconnects does not fail it for the others; the
// cache's own load budget still bounds it.
func (c *ttlCache[K, V]) run(ctx context.Context, key K, f *flight[V], load func(context.Context) (V, error)) {
	f.err = errLoadPanicked
	defer func() {
		c.mu.Lock()
		delete(c.flights, key)
		if f.err == nil {
			c.entries[key] = cacheEntry[V]{f.v, c.now()}
			c.trim()
		}
		c.mu.Unlock()
		close(f.done)
	}()
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.budget)
	defer cancel()
	f.v, f.err = load(lctx)
}
