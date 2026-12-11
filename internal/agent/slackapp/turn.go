package slackapp

import (
	"context"
	"log/slog"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/slack"
)

// turnCtx is slack.TurnCtx on the app's drain. Call stop when the turn is over.
func (a *App) turnCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	var drain context.Context
	if a.Work != nil {
		drain = a.Work.Ctx()
	}
	return slack.TurnCtx(ctx, drain)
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
		if !slack.TurnCut(tc, err) && err != nil && fail != nil {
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
