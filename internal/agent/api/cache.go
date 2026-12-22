package api

import (
	"context"
	"sync"
	"time"
)

// ttlCache keeps successful loads for ttl and lets one caller per key load at a time: the rest wait for it
// instead of each hitting Postgres. A failure is never kept, and a waiter that gives up (its ctx ends) leaves
// the load running for the others.
type ttlCache[K comparable, V any] struct {
	ttl     time.Duration
	now     func() time.Time
	mu      sync.Mutex
	entries map[K]cacheEntry[V]
	flights map[K]*flight[V]
}

type cacheEntry[V any] struct {
	v  V
	at time.Time
}

type flight[V any] struct {
	done chan struct{}
	v    V
	err  error
}

func newTTLCache[K comparable, V any](ttl time.Duration, now func() time.Time) *ttlCache[K, V] {
	return &ttlCache[K, V]{ttl: ttl, now: now, entries: map[K]cacheEntry[V]{}, flights: map[K]*flight[V]{}}
}

func (c *ttlCache[K, V]) get(ctx context.Context, key K, load func(context.Context) (V, error)) (V, error) {
	for {
		c.mu.Lock()
		if e, ok := c.entries[key]; ok && c.now().Sub(e.at) < c.ttl {
			c.mu.Unlock()
			return e.v, nil
		}
		if f, ok := c.flights[key]; ok {
			c.mu.Unlock()
			select {
			case <-f.done:
				if f.err == nil {
					return f.v, nil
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

		f.v, f.err = load(ctx)

		c.mu.Lock()
		delete(c.flights, key)
		if f.err == nil {
			c.entries[key] = cacheEntry[V]{f.v, c.now()}
		}
		c.mu.Unlock()
		close(f.done)
		return f.v, f.err
	}
}
