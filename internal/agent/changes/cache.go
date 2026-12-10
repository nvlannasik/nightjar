package changes

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// TimelineCache is this process's copy of the timelines, by Slack thread: 24 h, 500 entries.
type TimelineCache struct {
	mu    sync.Mutex
	m     map[string]cachedTimeline
	order []string
}

type cachedTimeline struct {
	t  *ChangeTimeline
	at time.Time
}

// NewTimelineCache returns an empty cache.
func NewTimelineCache() *TimelineCache { return &TimelineCache{m: map[string]cachedTimeline{}} }

func (c *TimelineCache) put(thread string, t *ChangeTimeline, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.order[:0]
	for _, k := range c.order {
		if now.Sub(c.m[k].at) > timelineMaxAge {
			delete(c.m, k)
		} else {
			kept = append(kept, k)
		}
	}
	c.order = kept
	if _, had := c.m[thread]; !had && len(c.order) >= timelineMaxLen {
		delete(c.m, c.order[0])
		c.order = c.order[1:]
	}
	if _, had := c.m[thread]; !had {
		c.order = append(c.order, thread)
	}
	c.m[thread] = cachedTimeline{t, now}
}

func (c *TimelineCache) get(thread string) *ChangeTimeline {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[thread].t
}

// Stored reads a thread's persisted timeline (incidents.Store).
type Stored interface {
	ChangesForThread(ctx context.Context, threadTs string) (json.RawMessage, error)
}

// TimelineFor is the timeline a rollback is gated on: this process's copy, else the incident row's.
func TimelineFor(ctx context.Context, c *TimelineCache, s Stored, threadID string) *ChangeTimeline {
	if threadID == "" {
		return nil
	}
	if c != nil {
		if t := c.get(threadID); t != nil {
			return t
		}
	}
	if s == nil {
		return nil
	}
	raw, err := s.ChangesForThread(ctx, threadID)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var t *ChangeTimeline
	if json.Unmarshal(raw, &t) != nil {
		return nil
	}
	return t
}
