package slack

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"
)

// noLeak fails the test if goroutines outlive it. Register it first: cleanups run last-in first-out,
// so everything else has been closed by the time it counts.
func noLeak(t *testing.T) {
	t.Helper()
	base := runtime.NumGoroutine()
	t.Cleanup(func() {
		for range 200 {
			if runtime.NumGoroutine() <= base {
				return
			}
			time.Sleep(10 * time.Millisecond) // settle only; never used for ordering
		}
		t.Errorf("goroutines leaked: %d > %d", runtime.NumGoroutine(), base)
	})
}

func TestThreadTurnsRunInOrder(t *testing.T) {
	noLeak(t)
	q := NewThreadQueue(nil, nil)
	var mu sync.Mutex
	var order []string
	add := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	aIn, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = q.Run(ctx, "T1", func(context.Context) error { close(aIn); <-release; add("a"); return nil })
	}()
	<-aIn
	bQueued := make(chan struct{})
	go func() {
		defer wg.Done()
		close(bQueued)
		_ = q.Run(ctx, "T1", func(context.Context) error { add("b"); return nil })
	}()
	<-bQueued
	close(release)
	wg.Wait()
	if len(order) != 2 || order[0] != "a" || order[1] != "b" {
		t.Fatalf("order %v", order)
	}
}

func TestDifferentThreadsRunInParallel(t *testing.T) {
	noLeak(t)
	q := NewThreadQueue(nil, nil)
	aIn, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		_ = q.Run(ctx, "T1", func(context.Context) error { close(aIn); <-release; return nil })
		close(done)
	}()
	<-aIn
	ran := false
	if err := q.Run(ctx, "T2", func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatal("T2 stalled behind T1", err)
	}
	close(release)
	<-done
}

func TestFailedTurnReleasesNext(t *testing.T) {
	noLeak(t)
	q := NewThreadQueue(nil, nil)
	boom := errors.New("boom")
	if err := q.Run(ctx, "T1", func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	ran := false
	_ = q.Run(ctx, "T1", func(context.Context) error { ran = true; return nil })
	if !ran {
		t.Fatal("thread wedged")
	}
	func() {
		defer func() { _ = recover() }()
		_ = q.Run(ctx, "T1", func(context.Context) error { panic("x") })
	}()
	if err := q.Run(ctx, "T1", func(context.Context) error { return nil }); err != nil {
		t.Fatal("wedged after panic", err)
	}
}

func TestTailsDoNotGrow(t *testing.T) {
	noLeak(t)
	q := NewThreadQueue(nil, nil)
	_ = q.Run(ctx, "T1", func(context.Context) error { return nil })
	aIn, release := make(chan struct{}), make(chan struct{})
	slowDone, afterDone := make(chan struct{}), make(chan struct{})
	go func() {
		_ = q.Run(ctx, "T2", func(context.Context) error { close(aIn); <-release; return nil })
		close(slowDone)
	}()
	<-aIn
	bIn, bRelease := make(chan struct{}), make(chan struct{})
	aTurn := tail(q, "T2")
	go func() {
		_ = q.Run(ctx, "T2", func(context.Context) error { close(bIn); <-bRelease; return nil })
		close(afterDone)
	}()
	tailMovedFrom(q, "T2", aTurn)
	close(release)
	<-slowDone
	<-bIn
	if !q.Busy(ctx, "T2") {
		t.Fatal("newer turn's link must survive the older one settling")
	}
	close(bRelease)
	<-afterDone
	q.mu.Lock()
	n := len(q.tails)
	q.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d entries left", n)
	}
}

// A turn cancelled while waiting must not let its successor overtake the turn ahead.
func TestCancelledWaiterDoesNotLetSuccessorOvertake(t *testing.T) {
	noLeak(t)
	q := NewThreadQueue(nil, nil)
	aIn, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = q.Run(ctx, "T1", func(context.Context) error { close(aIn); <-release; return nil })
	}()
	<-aIn
	aTurn := tail(q, "T1")
	bctx, cancelB := context.WithCancel(ctx)
	bDone := make(chan error, 1)
	go func() { bDone <- q.Run(bctx, "T1", func(context.Context) error { return nil }) }()
	tailMovedFrom(q, "T1", aTurn)
	bTurn := tail(q, "T1")
	cancelB()
	if err := <-bDone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	aEnded := make(chan struct{})
	cRan := make(chan bool, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = q.Run(ctx, "T1", func(context.Context) error {
			select {
			case <-aEnded:
				cRan <- true
			default:
				cRan <- false
			}
			return nil
		})
	}()
	tailMovedFrom(q, "T1", bTurn) // c queued behind b's aborted link
	close(aEnded)
	close(release)
	wg.Wait()
	if !<-cRan {
		t.Fatal("c ran before a finished")
	}
}

func tail(q *ThreadQueue, thread string) *turn {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.tails[thread]
}

// tailMovedFrom blocks until a newer turn has registered behind old (registration precedes waiting).
func tailMovedFrom(q *ThreadQueue, thread string, old *turn) {
	for tail(q, thread) == old {
		runtime.Gosched()
	}
}

func TestSemaphoreLimitAndCancel(t *testing.T) {
	noLeak(t)
	s := NewSemaphore(1)
	if err := s.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	res := make(chan error, 1)
	go func() { res <- s.Acquire(cctx) }()
	cancel()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatal("a waiter must be cancellable", err)
	}
	s.Release()
	if err := s.Acquire(ctx); err != nil { // the cancelled waiter took no slot
		t.Fatal(err)
	}
	s.Release()
}

// A turn queued behind the semaphore holds the thread's lease, and gives it back when cancelled.
func TestTurnWaitingForSlotIsCancellableAndFreesLease(t *testing.T) {
	noLeak(t)
	c, _, clk := newEnv(t)
	sem := NewSemaphore(1)
	q := NewThreadQueue(NewLock(c, clk.opts(Options{Lease: time.Hour})), sem)
	hold, in := make(chan struct{}), make(chan struct{})
	aDone := make(chan struct{})
	go func() {
		_ = q.Run(ctx, "T1", func(context.Context) error { close(in); <-hold; return nil })
		close(aDone)
	}()
	<-in
	bctx, cancel := context.WithCancel(ctx)
	bDone := make(chan error, 1)
	go func() { bDone <- q.Run(bctx, "T2", func(context.Context) error { return nil }) }()
	for !q.lock.Held(ctx, "T2") { // b holds T2's lease while it waits for a slot
		runtime.Gosched()
	}
	cancel()
	if err := <-bDone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if q.lock.Held(ctx, "T2") {
		t.Fatal("lease kept after a cancelled wait")
	}
	close(hold)
	<-aDone
}

func TestTwoPodsOneThread(t *testing.T) {
	noLeak(t)
	c, _, clk := newEnv(t)
	long := Options{Lease: time.Hour}
	a := NewThreadQueue(NewLock(c, clk.opts(long)), nil)
	b := NewThreadQueue(NewLock(c, clk.opts(long)), nil)
	in, release, aDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		_ = a.Run(ctx, "T1", func(context.Context) error { close(in); <-release; return nil })
		close(aDone)
	}()
	<-in
	if !b.Busy(ctx, "T1") {
		t.Fatal("B must see A's turn as busy")
	}
	close(release)
	<-aDone
	if b.Busy(ctx, "T1") {
		t.Fatal("still busy")
	}
}
