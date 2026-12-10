package slack

import (
	"context"
	"sync"
)

// Semaphore bounds how many investigations run at once (TS Semaphore). Waiters are served in
// arrival order (channel sends queue FIFO) and a waiter can be cancelled.
type Semaphore struct{ slots chan struct{} }

func NewSemaphore(limit int) *Semaphore { return &Semaphore{slots: make(chan struct{}, max(limit, 1))} }

// Acquire waits for a slot; it returns ctx's error, holding nothing, if ctx ends first.
func (s *Semaphore) Acquire(ctx context.Context) error {
	select {
	case s.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Semaphore) Release() { <-s.slots }

// turn is one link of a thread's chain. A turn cancelled while waiting sets after, so its
// successor still waits for the turn ahead of it and never overtakes it.
type turn struct {
	done  chan struct{}
	after *turn
}

func (t *turn) wait(ctx context.Context) error {
	for ; t != nil; t = t.after {
		select {
		case <-t.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// ThreadQueue serialises turns per Slack thread: in this pod first-come first-served, then across
// pods through the Lock lease. The semaphore is taken last, inside the lease, so a turn waiting for
// a slot holds the thread (and a turn waiting for the thread holds no slot).
type ThreadQueue struct {
	lock *Lock
	sem  *Semaphore

	mu    sync.Mutex
	tails map[string]*turn
}

// NewThreadQueue: lock and sem may be nil (no cross-pod lease / no global bound).
func NewThreadQueue(lock *Lock, sem *Semaphore) *ThreadQueue {
	return &ThreadQueue{lock: lock, sem: sem, tails: map[string]*turn{}}
}

// Busy is true while a turn for the thread is queued or running, here or on another pod.
func (q *ThreadQueue) Busy(ctx context.Context, thread string) bool {
	q.mu.Lock()
	_, ok := q.tails[thread]
	q.mu.Unlock()
	return ok || (q.lock != nil && q.lock.Held(ctx, thread))
}

// Run waits for the thread's earlier turns, takes the lease and a semaphore slot, runs fn and
// releases everything, also when fn fails or panics. It returns fn's error, or ctx's error when
// ctx ended while waiting. fn's error is returned as is: a cut turn is fn's ctx.Err().
func (q *ThreadQueue) Run(ctx context.Context, thread string, fn func(context.Context) error) error {
	me := &turn{done: make(chan struct{})}
	q.mu.Lock()
	prev := q.tails[thread]
	q.tails[thread] = me
	q.mu.Unlock()
	defer q.finish(thread, me)

	if err := prev.wait(ctx); err != nil {
		me.after = prev // closed by finish; the successor still waits for prev
		return err
	}
	if q.lock == nil {
		return q.withSlot(ctx, fn)
	}
	return q.lock.Run(ctx, thread, func(ctx context.Context) error { return q.withSlot(ctx, fn) })
}

func (q *ThreadQueue) withSlot(ctx context.Context, fn func(context.Context) error) error {
	if q.sem != nil {
		if err := q.sem.Acquire(ctx); err != nil {
			return err
		}
		defer q.sem.Release()
	}
	return fn(ctx)
}

// finish clears the map entry only while this turn is still the tail, so a slow turn settling
// late never unlinks a newer one.
func (q *ThreadQueue) finish(thread string, me *turn) {
	q.mu.Lock()
	if q.tails[thread] == me {
		delete(q.tails, thread)
	}
	q.mu.Unlock()
	close(me.done)
}
