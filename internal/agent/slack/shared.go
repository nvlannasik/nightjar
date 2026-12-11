package slack

import (
	"context"
	"sync"
)

// Shared is the per-pod state the alert router (intake) and the Slack app (slackapp) must hold ONE of
// each of, the same values on both sides: the thread queue (an alert and a mention in one thread run
// in order), the semaphore (MAX_CONCURRENT_INVESTIGATIONS counts both) and the in-flight work (the
// drain waits for, cuts and names both, one notice per thread). Build it once and hand the same value
// to intake.Deps and slackapp.Deps.
//
// The nil rule, the same in both packages: Queue is required (both New panic without it, so a wiring
// fault fails the start, never the first alert); Sem nil = unbounded; Work nil = no drain (turns ignore
// cancellation and nothing is tracked).
type Shared struct {
	Queue *ThreadQueue
	Sem   *Semaphore
	Work  *InFlightWork[Accepted]
}

// Require panics when Queue is nil; who names the caller's package.
func (s Shared) Require(who string) {
	if s.Queue == nil {
		panic(who + ": slack.Shared.Queue is required")
	}
}

// TurnCtx is TurnCtx(parent, Work's ctx).
func (s Shared) TurnCtx(parent context.Context) (context.Context, context.CancelFunc) {
	var drain context.Context
	if s.Work != nil {
		drain = s.Work.Ctx()
	}
	return TurnCtx(parent, drain)
}

// Track is Work.Track; without Work, done does nothing.
func (s Shared) Track(a Accepted) (done func()) {
	if s.Work == nil {
		return func() {}
	}
	return s.Work.Track(a)
}

// Draining is true once the drain has ended: nothing new may start.
func (s Shared) Draining() bool { return s.Work != nil && s.Work.Ctx().Err() != nil }

// Acquire takes a semaphore slot; release is idempotent. It returns ctx's error, holding nothing, when
// ctx ends first. Without Sem every caller has a slot at once.
func (s Shared) Acquire(ctx context.Context) (release func(), err error) {
	if s.Sem == nil {
		return func() {}, nil
	}
	if err := s.Sem.Acquire(ctx); err != nil {
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(s.Sem.Release) }, nil
}
