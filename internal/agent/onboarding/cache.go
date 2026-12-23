package onboarding

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// BuildFunc builds one cluster's model for a namespace scope; nil = could not.
type BuildFunc func(ctx context.Context, cluster, ns string) *ClusterModel

type cacheEntry struct {
	at       time.Time
	model    *ClusterModel
	building chan struct{}
	failedAt time.Time // the last build that gave nothing; zero after one that did
}

// failedBackoff is how long Peek, which a page polls, waits after a failed build before reading the inventory
// again. Get, the Slack tour's, is never held back.
const failedBackoff = 30 * time.Second

// ClusterModelCache caches models 5 min per cluster and namespace scope. A stale model is served
// while a rebuild runs; Peek never waits; a failed rebuild keeps the last good model. Per process:
// replicas each build their own.
type ClusterModelCache struct {
	build BuildFunc
	// buildTimeout bounds a rebuild: a hung build is abandoned and `building` cleared so the key refreshes.
	buildTimeout time.Duration
	ttl          time.Duration
	now          func() time.Time
	mu           sync.Mutex
	m            map[[2]string]*cacheEntry
}

// NewClusterModelCache: ttl 0 means 5 min, now nil means time.Now.
func NewClusterModelCache(build BuildFunc, ttl time.Duration, now func() time.Time) *ClusterModelCache {
	if ttl == 0 {
		ttl = 5 * time.Minute
	}
	if now == nil {
		now = time.Now
	}
	return &ClusterModelCache{build: build, buildTimeout: 45 * time.Second, ttl: ttl, now: now, m: map[[2]string]*cacheEntry{}}
}

// rebuild starts (or joins) the build for key; the caller holds mu. The build outlives ctx's cancel.
func (c *ClusterModelCache) rebuild(ctx context.Context, key [2]string) chan struct{} {
	e := c.m[key]
	if e == nil {
		e = &cacheEntry{}
		c.m[key] = e
	}
	if e.building != nil {
		return e.building
	}
	done := make(chan struct{})
	e.building = done
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.buildTimeout)
	go func() {
		defer cancel()
		model := c.buildWithin(bg, key)
		c.mu.Lock()
		if model != nil {
			e.model, e.at, e.failedAt = model, c.now(), time.Time{}
		} else {
			e.failedAt = c.now()
		}
		e.building = nil
		c.mu.Unlock()
		close(done)
	}()
	return done
}

// buildWithin returns nil when ctx ends first, even if the build ignores its ctx.
func (c *ClusterModelCache) buildWithin(ctx context.Context, key [2]string) *ClusterModel {
	ch := make(chan *ClusterModel, 1)
	go func() { ch <- c.safeBuild(ctx, key) }()
	select {
	case m := <-ch:
		return m
	case <-ctx.Done():
		slog.Warn("onboarding: model build timed out", "cluster", key[0], "scope", key[1])
		return nil
	}
}

func (c *ClusterModelCache) safeBuild(ctx context.Context, key [2]string) (m *ClusterModel) {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("onboarding: model build panicked", "cluster", key[0], "scope", key[1], "panic", r)
			m = nil
		}
	}()
	return c.build(ctx, key[0], key[1])
}

func (c *ClusterModelCache) fresh(e *cacheEntry) bool { return c.now().Sub(e.at) < c.ttl }

// Get is the model, waiting for a build only when none is cached.
func (c *ClusterModelCache) Get(ctx context.Context, cluster, ns string) *ClusterModel {
	key := [2]string{cluster, ns}
	c.mu.Lock()
	e := c.m[key]
	if e != nil && e.model != nil {
		m := e.model
		if !c.fresh(e) {
			c.rebuild(ctx, key)
		}
		c.mu.Unlock()
		return m
	}
	done := c.rebuild(ctx, key)
	c.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[key].model
}

// Peek is the cached model (nil when cold); never waits, and kicks a build when cold or stale.
func (c *ClusterModelCache) Peek(ctx context.Context, cluster, ns string) *ClusterModel {
	key := [2]string{cluster, ns}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.m[key]
	if (e == nil || e.model == nil || !c.fresh(e)) && (e == nil || e.building != nil || c.now().Sub(e.failedAt) >= failedBackoff) {
		c.rebuild(ctx, key)
	}
	if e = c.m[key]; e != nil {
		return e.model
	}
	return nil
}
