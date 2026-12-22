package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
)

// ShutdownDeadline bounds Shutdown as a whole. It is the chart's terminationGracePeriodSeconds (120)
// minus 10 s for main's exit and the trace flush before the SIGKILL: change the two together.
const ShutdownDeadline = 110 * time.Second

const (
	drainBudget   = 40 * time.Second // TS SHUTDOWN_DRAIN_MS: what accepted work gets to finish
	routingBudget = 15 * time.Second // webhook routing is reads and one post
	// cutoffMargin is how long before the deadline the steps after the store are cut (I2): what a cut run
	// still does, its Finish, is bounded by the same cleanup timeout.
	cutoffMargin = intake.CleanupTimeout
)

// step is one named piece of Shutdown: a wait (abandoned at the deadline) or a close (only once every wait ended).
type step struct {
	name string
	run  func()
}

// stopper is Shutdown's handle on each piece it stops. The 3e order lives in run, so a test runs that
// order over fakes; (*Agent).stopper maps the agent's own handles one to one.
type stopper struct {
	cancel      func() // stopping, then the run, resume and poll contexts end (Slack's Run is not awaited)
	cutoff      func() // ends the steps after the store (intake WorkerDeps.Cutoff)
	server      func(context.Context) error
	waitRouting func(context.Context) bool
	drain       func(time.Duration) []slack.Accepted
	notify      func(context.Context, []slack.Accepted)

	routerWait, appWait, loopsWait, recorder func()

	closes []step
}

// Shutdown is TS's SIGTERM handler in the 3e order, under ONE deadline (ctx's; main passes
// ShutdownDeadline). Nothing new arrives, accepted work gets the drain, what it cut is told and its
// alerts kept for the next pod, every wait ends, and only then do the clients close: the dispatcher
// after the waits, since an approved open_pr waits on its reply. A wait still running at the deadline
// is abandoned, and the error names it. Then nothing is closed: the abandoned work still holds those
// clients (a closed dispatcher would fail an open_pr the worker may still open, a closed MCP would let
// a poll pass record a check on failed reads, pool.Close would block until its connections return).
// The process exit releases them, and what was abandoned recovers: a cut investigation from the
// resume queue, a write left executing through the stuck-execution sweeper, a claimed check after its lease.
func (a *Agent) Shutdown(ctx context.Context) error { return a.stopper().run(ctx) }

func (a *Agent) stopper() stopper {
	return stopper{
		cancel: a.cancelLoops, cutoff: a.cancelCutoff,
		server: a.server.Shutdown, waitRouting: a.router.WaitRouting,
		drain: a.shared.Work.Drain, notify: a.notifier.Notify,
		routerWait: a.router.Wait, appWait: a.app.Wait, loopsWait: a.loops.Wait, recorder: a.recorder.Drain,
		closes: a.closers(),
	}
}

// closers are Shutdown's last steps, run only once every wait ended (and by Build when it fails, with nothing
// running): the dispatcher after the work that waits on it, the MCP clients before the bridges' dispatcher,
// then the cache and the two pools (the API's, then the agent's). A nil one closes as a no-op.
func (a *Agent) closers() []step {
	return []step{
		{"sqs dispatcher", func() {
			if a.dispatcher != nil {
				a.dispatcher.Shutdown()
			}
		}},
		{"mcp", func() {
			if a.tools != nil {
				_ = a.tools.Close()
			}
		}},
		{"mcp dispatcher", func() {
			if a.mcpDispatcher != nil {
				a.mcpDispatcher.Shutdown()
			}
		}},
		{"cache", func() {
			if a.cache != nil {
				a.cache.Close()
			}
		}},
		{"api pool", func() {
			if a.apiPool != nil {
				a.apiPool.Close()
			}
		}},
		{"pool", func() {
			if a.pool != nil {
				a.pool.Close()
			}
		}},
	}
}

func (s stopper) run(ctx context.Context) error {
	s.cancel()
	cut, cancelCut := cutoffCtx(ctx)
	defer cancelCut() // at the latest when Shutdown returns
	context.AfterFunc(cut, s.cutoff)
	waits := []step{
		{"the HTTP server", func() {
			sctx, cancel := context.WithTimeout(ctx, haltTimeout) // a slow upload must not hold the drain back
			defer cancel()
			_ = s.server(sctx)
		}},
		{"alert routing", func() { s.routing(ctx) }},
		{"the drain", func() { s.notify(ctx, s.drain(drainBudget)) }},
		{"alert investigations", s.routerWait},
		{"Slack handlers and approved writes", s.appWait},
		{"the loops (poller, digest, host-watch, resumer)", s.loopsWait},
		{"trace writes", s.recorder},
	}
	for _, w := range waits {
		if !within(ctx, w.run) {
			slog.Error(fmt.Sprintf("[shutdown] deadline passed while waiting for %s — abandoned, and the waits after it skipped; "+
				"the clients stay open for the process exit. A cut investigation resumes from the resume queue, a write left executing is swept", w.name))
			return fmt.Errorf("shutdown deadline passed while waiting for %s", w.name)
		}
	}
	for _, c := range s.closes {
		c.run()
	}
	return nil
}

// routing waits for webhook routing in flight, bounded: past routingBudget the drain goes on without it.
func (s stopper) routing(ctx context.Context) {
	rctx, cancel := context.WithTimeout(ctx, routingBudget)
	defer cancel()
	if !s.waitRouting(rctx) && ctx.Err() == nil {
		slog.Warn(fmt.Sprintf("[shutdown] alert routing still running after %ds — draining without it", int(routingBudget.Seconds())))
	}
}

// cutoffCtx ends cutoffMargin before ctx's deadline (at once when less is left), or with ctx.
func cutoffCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if dl, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, dl.Add(-cutoffMargin))
	}
	return context.WithCancel(ctx)
}

// within runs f and reports whether it returned before ctx ended; a late f keeps running, abandoned.
func within(ctx context.Context, f func()) bool {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		select {
		case <-done: // finished as the deadline fell
			return true
		default:
			return false
		}
	}
}
