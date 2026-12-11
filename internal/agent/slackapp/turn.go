package slackapp

import (
	"context"
	"log/slog"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/slack"
)

// turnCtx is ctx's values on the drain's cancellation: a turn must outlive the event that started it,
// but not the shutdown. Call stop when the turn is over.
func (a *App) turnCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if a.Work == nil {
		return c, cancel
	}
	stop := context.AfterFunc(a.Work.Ctx(), cancel)
	return c, func() { stop(); cancel() }
}

func (a *App) track(channel, thread string) func() {
	if a.Work == nil {
		return func() {}
	}
	return a.Work.Track(slack.Accepted{Channel: channel, ThreadTs: thread, Kind: slack.KindMention})
}

// queueTurn runs work as the thread's next turn: tracked so the drain waits for and names it, on the
// drain's ctx, linked into the thread's chain before it returns (two mentions run in the order they
// came), and guarded so a panic is an error and never the pod. fail is told the error of a turn the
// drain did NOT cut: a cut turn posts nothing, the drain's notice is the thread's one message.
func (a *App) queueTurn(ctx context.Context, channel, thread, what string, work func(tc context.Context) error, fail func(tc context.Context, err error)) {
	turn, stop := a.turnCtx(ctx)
	done := a.track(channel, thread)
	a.bg.Add(1)
	res := a.Queue.Go(turn, thread, func(tc context.Context) error {
		err := slack.Guard(tc, what, func() error { return work(tc) })
		if err != nil && !slack.TurnCut(tc, err) && !slack.TurnCut(turn, err) && turn.Err() == nil && fail != nil {
			fail(tc, err)
		}
		return err
	})
	go func() {
		defer a.bg.Done()
		defer stop()
		defer done()
		if err := <-res; err != nil {
			slog.DebugContext(turn, what+" ended without an answer", "thread", thread, "err", err)
		}
	}()
}

// acquire takes a slot of the investigation semaphore inside the turn (waiting for the thread's turn
// never holds one); nil when ctx ended first. release is idempotent: the cluster question gives its
// slot back before it posts.
func (a *App) acquire(ctx context.Context) (release func()) {
	if a.Sem == nil {
		return func() {}
	}
	if a.Sem.Acquire(ctx) != nil {
		return nil
	}
	var once sync.Once
	return func() { once.Do(a.Sem.Release) }
}
