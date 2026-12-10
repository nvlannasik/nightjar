package slack

import (
	"context"
	"sync"
)

// Semaphore bounds how many investigations run at once (TS Semaphore). Waiters are served in
// arrival order (channel sends queue FIFO) and a waiter can be cancelled.
type Semaphore struct{ slots chan struct{} }

func NewSemaphore(limit int) *Semaphore { return &Semaphore{slots: make(chan struct{}, max(limit, 1))} }

// Acquire waits for a slot; it returns ctx's error, holding nothing, if ctx ends first. A ctx that
// is already done never wins a slot.
func (s *Semaphore) Acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Semaphore) Release() { <-s.slots }

// turn is one link of a thread's chain; done closes when the turn, and every turn ahead of it, is over.
type turn struct{ done chan struct{} }

// ThreadQueue serialises turns per Slack thread: in this pod first-come first-served, then across
// pods through the Lock lease. It takes no semaphore: a caller whose work needs a slot takes it
// inside fn, as the TS alert path does.
type ThreadQueue struct {
	lock *Lock

	mu    sync.Mutex
	tails map[string]*turn
}

// NewThreadQueue: lock may be nil (no cross-pod lease).
func NewThreadQueue(lock *Lock) *ThreadQueue {
	return &ThreadQueue{lock: lock, tails: map[string]*turn{}}
}

// Busy is true while a turn for the thread is queued or running, here or on another pod.
func (q *ThreadQueue) Busy(ctx context.Context, thread string) bool {
	q.mu.Lock()
	_, ok := q.tails[thread]
	q.mu.Unlock()
	return ok || (q.lock != nil && q.lock.Held(ctx, thread))
}

// Run waits for the thread's earlier turns, takes the lease, runs fn and releases everything, also
// when fn fails or panics. It returns fn's error, or ctx's error when ctx ended while waiting. fn's
// error is returned as is: a cut turn is fn's ctx.Err(). The caller takes the Semaphore inside fn
// when the work needs one.
func (q *ThreadQueue) Run(ctx context.Context, thread string, fn func(context.Context) error) error {
	me, prev := q.link(thread)
	return q.run(ctx, thread, me, prev, fn)
}

// Go is Run on its own goroutine, with the turn linked into the thread's chain before it returns: two
// Go calls in sequence run in that sequence, which two goroutines each calling Run would not promise.
// The result arrives on the returned channel, once.
func (q *ThreadQueue) Go(ctx context.Context, thread string, fn func(context.Context) error) <-chan error {
	me, prev := q.link(thread)
	res := make(chan error, 1)
	go func() { res <- q.run(ctx, thread, me, prev, fn) }()
	return res
}

func (q *ThreadQueue) link(thread string) (me, prev *turn) {
	me = &turn{done: make(chan struct{})}
	q.mu.Lock()
	prev = q.tails[thread]
	q.tails[thread] = me
	q.mu.Unlock()
	return me, prev
}

func (q *ThreadQueue) run(ctx context.Context, thread string, me, prev *turn, fn func(context.Context) error) error {
	if prev != nil {
		select {
		case <-prev.done:
		case <-ctx.Done():
			// Cancelled in line: this link stays until the turn ahead is over, so the thread is
			// still busy and a later turn cannot overtake it.
			go func() { <-prev.done; q.finish(thread, me) }()
			return ctx.Err()
		}
	}
	defer q.finish(thread, me)
	if q.lock == nil {
		return fn(ctx)
	}
	return q.lock.Run(ctx, thread, fn)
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
