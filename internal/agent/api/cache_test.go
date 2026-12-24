package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// queued waits until n callers wait on key's flight, so a test fails if single-flight breaks instead of sleeping.
func queued[K comparable, V any](t *testing.T, c *ttlCache[K, V], key K, n int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		f := c.flights[key]
		c.mu.Unlock()
		if f != nil && f.waiters.Load() >= n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%d callers never queued", n)
}

func TestCacheSingleLoad(t *testing.T) {
	c := newTTLCache[string, int](time.Minute, time.Now, requestBudget)
	var loads atomic.Int32
	release := make(chan struct{})
	load := func(context.Context) (int, error) { loads.Add(1); <-release; return 7, nil }
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, err := c.get(context.Background(), "k", load); v != 7 || err != nil {
				t.Errorf("%d %v", v, err)
			}
		}()
	}
	queued(t, c, "k", 19)
	close(release)
	wg.Wait()
	if loads.Load() != 1 {
		t.Fatalf("%d loads", loads.Load())
	}
}

func TestCacheWaiterLeavesLoadGoesOn(t *testing.T) {
	c := newTTLCache[string, int](time.Minute, time.Now, requestBudget)
	release, started := make(chan struct{}), make(chan struct{})
	done := make(chan int)
	go func() {
		v, _ := c.get(context.Background(), "k", func(context.Context) (int, error) { close(started); <-release; return 5, nil })
		done <- v
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.get(ctx, "k", func(context.Context) (int, error) { t.Error("second load"); return 0, nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter: %v", err)
	}
	close(release)
	if v := <-done; v != 5 {
		t.Fatalf("the load was lost: %d", v)
	}
	if v, _ := c.get(context.Background(), "k", nil); v != 5 {
		t.Fatalf("not cached: %d", v)
	}
}

func TestCacheFailureIsNotKeptAndNextWaiterLoads(t *testing.T) {
	c := newTTLCache[string, int](time.Minute, time.Now, requestBudget)
	started, release := make(chan struct{}), make(chan struct{})
	failed := make(chan error)
	go func() {
		_, err := c.get(context.Background(), "k", func(context.Context) (int, error) { close(started); <-release; return 0, errors.New("boom") })
		failed <- err
	}()
	<-started
	got := make(chan int)
	go func() {
		v, _ := c.get(context.Background(), "k", func(context.Context) (int, error) { return 9, nil })
		got <- v
	}()
	queued(t, c, "k", 1)
	close(release)
	if err := <-failed; err == nil {
		t.Fatal("the loader's error was swallowed")
	}
	if v := <-got; v != 9 {
		t.Fatalf("the waiter did not load after the failure: %d", v)
	}
}

func TestCacheExpires(t *testing.T) {
	now := time.Unix(100, 0)
	c := newTTLCache[string, int](time.Minute, func() time.Time { return now }, requestBudget)
	n := 0
	load := func(context.Context) (int, error) { n++; return n, nil }
	c.get(context.Background(), "k", load)
	now = now.Add(time.Minute - 1)
	if v, _ := c.get(context.Background(), "k", load); v != 1 {
		t.Fatal(v)
	}
	now = now.Add(2)
	if v, _ := c.get(context.Background(), "k", load); v != 2 {
		t.Fatal(v)
	}
}

func TestCachePanicDoesNotWedgeKey(t *testing.T) {
	c := newTTLCache[string, int](time.Minute, time.Now, requestBudget)
	started, release := make(chan struct{}), make(chan struct{})
	panicked := make(chan any)
	go func() {
		defer func() { panicked <- recover() }()
		_, _ = c.get(context.Background(), "k", func(context.Context) (int, error) { close(started); <-release; panic("boom") })
	}()
	<-started
	got := make(chan int)
	go func() {
		v, _ := c.get(context.Background(), "k", func(context.Context) (int, error) { return 3, nil })
		got <- v
	}()
	queued(t, c, "k", 1)
	close(release)
	if <-panicked == nil {
		t.Fatal("the panic did not reach the caller")
	}
	if v := <-got; v != 3 {
		t.Fatalf("the queued waiter: %d", v)
	}
	if v, err := c.get(context.Background(), "k2", func(context.Context) (int, error) { return 4, nil }); v != 4 || err != nil {
		t.Fatal(v, err)
	}
	c.mu.Lock()
	delete(c.entries, "k")
	c.mu.Unlock()
	if v, _ := c.get(context.Background(), "k", func(context.Context) (int, error) { return 5, nil }); v != 5 {
		t.Fatalf("a later caller: %d", v)
	}
}

func TestCacheLoadSurvivesFirstCallerLeaving(t *testing.T) {
	c := newTTLCache[string, int](time.Minute, time.Now, requestBudget)
	var loads atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan int)
	go func() {
		v, _ := c.get(ctx, "k", func(lctx context.Context) (int, error) {
			loads.Add(1)
			close(started)
			<-release
			return 8, lctx.Err()
		})
		first <- v
	}()
	<-started
	second := make(chan int)
	go func() {
		v, _ := c.get(context.Background(), "k", func(context.Context) (int, error) { loads.Add(1); return 0, nil })
		second <- v
	}()
	queued(t, c, "k", 1)
	cancel() // the client that started the load disconnects
	close(release)
	if v := <-second; v != 8 {
		t.Fatalf("waiter got %d", v)
	}
	if v := <-first; v != 8 || loads.Load() != 1 {
		t.Fatalf("first %d, %d loads", v, loads.Load())
	}
}

// A load runs under the budget its cache was given, not the request's.
func TestCacheLoadRunsUnderItsOwnBudget(t *testing.T) {
	c := newTTLCache[string, int](time.Minute, time.Now, 40*time.Second)
	var left time.Duration
	_, _ = c.get(context.Background(), "k", func(ctx context.Context) (int, error) {
		d, ok := ctx.Deadline()
		if !ok {
			t.Error("no deadline")
		}
		left = time.Until(d)
		return 1, nil
	})
	if left < 39*time.Second || left > 40*time.Second {
		t.Errorf("the load had %s", left)
	}
	short := newTTLCache[string, int](time.Minute, time.Now, 50*time.Millisecond)
	if _, err := short.get(context.Background(), "k", func(ctx context.Context) (int, error) { <-ctx.Done(); return 0, ctx.Err() }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a load past its budget: %v", err)
	}
}

func TestCacheBoundedKeepsTheNewest(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	c := newTTLCache[int, int](time.Minute, func() time.Time { return now }, time.Second).bounded(3)
	for i := range 10 {
		now = now.Add(time.Second)
		if _, err := c.get(t.Context(), i, func(context.Context) (int, error) { return i, nil }); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := c.entries[9]; len(c.entries) != 3 || !ok {
		t.Errorf("%d entries, newest kept: %v", len(c.entries), ok)
	}
}
