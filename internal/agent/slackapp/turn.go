package slackapp

import (
	"context"
	"log/slog"

	"github.com/nvlannasik/nightjar/internal/agent/slack"
)

// queueTurn runs work as the thread's next turn: tracked so the drain waits for and names it, on the
// drain's ctx, linked into the thread's chain before it returns (two mentions run in the order they
// came), and guarded so a panic is an error and never the pod. fail is told the error of a turn the
// drain did NOT cut: a cut turn posts nothing, the drain's notice is the thread's one message.
// over (nil = none) runs once the turn is finished with, before Wait returns: answered, failed, panicked, or cut
// in line or running.
func (a *App) queueTurn(ctx context.Context, channel, thread, what string, work func(tc context.Context) error, fail func(tc context.Context, err error), over func()) {
	turn, stop := a.TurnCtx(ctx)
	done := a.Track(slack.Accepted{Channel: channel, ThreadTs: thread, Kind: slack.KindMention})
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
		if over != nil {
			defer over()
		}
		defer stop()
		defer done()
		if err := <-res; err != nil {
			slog.DebugContext(turn, what+" ended without an answer", "thread", thread, "err", err)
		}
	}()
}
