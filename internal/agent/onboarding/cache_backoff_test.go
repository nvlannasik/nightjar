package onboarding

import (
	"context"
	"sync"
	"testing"
	"time"
)

// A page polls Peek: after a failed build it waits 30 s before another full inventory read, while the Slack
// tour (Get) is never held back by what a poll saw.
func TestPeekWaitsThirtySecondsAfterAFailedBuildButGetDoesNot(t *testing.T) {
	var mu sync.Mutex
	now, builds := time.Unix(0, 0), 0
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	count := func() int { mu.Lock(); defer mu.Unlock(); return builds }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	c := NewClusterModelCache(func(context.Context, string, string) *ClusterModel {
		mu.Lock()
		defer mu.Unlock()
		builds++
		return nil
	}, 0, clock)
	ctx := context.Background()
	c.Peek(ctx, "dev", "")
	waitFor(t, func() bool { return count() == 1 })
	time.Sleep(20 * time.Millisecond) // the failed build has been recorded
	c.Peek(ctx, "dev", "")
	advance(29 * time.Second)
	c.Peek(ctx, "dev", "")
	time.Sleep(20 * time.Millisecond)
	if count() != 1 {
		t.Fatalf("%d builds inside the 30 s", count())
	}
	c.Get(ctx, "dev", "") // a tour builds at once
	if count() != 2 {
		t.Fatalf("Get was held back: %d builds", count())
	}
	advance(31 * time.Second)
	c.Peek(ctx, "dev", "")
	waitFor(t, func() bool { return count() == 3 })
}
