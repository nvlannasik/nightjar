package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCacheSingleLoad(t *testing.T) {
	c := newTTLCache[string, int](time.Minute, time.Now)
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
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if loads.Load() != 1 {
		t.Fatalf("%d loads", loads.Load())
	}
}

func TestCacheWaiterLeavesLoadGoesOn(t *testing.T) {
	c := newTTLCache[string, int](time.Minute, time.Now)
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
	c := newTTLCache[string, int](time.Minute, time.Now)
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
	time.Sleep(50 * time.Millisecond) // the second caller is now waiting on the first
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
	c := newTTLCache[string, int](time.Minute, func() time.Time { return now })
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
