package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/digest"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

// haltTimeout bounds the HTTP server's close when Run ends without Shutdown (its ctx, a fatal loop).
const haltTimeout = 5 * time.Second

// buildLoops makes what Run starts and Shutdown stops: the HTTP server on PORT (node's 60 s
// header timeout) and one context per shutdown step (the Slack run, the resumer, the pollers).
func (a *Agent) buildLoops() {
	a.server = &http.Server{Addr: port(a.cfg), Handler: a.newHandler(), ReadHeaderTimeout: 60 * time.Second}
	a.runCtx, a.cancelRun = context.WithCancel(context.Background())
	a.resumeCtx, a.cancelResume = context.WithCancel(context.Background())
	a.pollCtx, a.cancelPoll = context.WithCancel(context.Background())
}

// Run starts what TS start() started, under the same conditions, and returns once every loop has
// stopped: the HTTP server, the Slack socket client, the verification poller (only with Postgres, whose
// tick also reconciles incidents and prunes traces), the digest, host-watch and the resumer. The listen
// happens first, so a taken port fails Run before anything else starts (TS start() rejected).
//
// SIGTERM goes through Shutdown, which cancels the loops in order. Pass Run a ctx that outlives the
// signal: ending it, or a loop failing for good (the server, the socket client), halts every loop at
// once without the drain, and Run returns that failure.
func (a *Agent) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", a.server.Addr)
	if err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() { a.halt(nil) })()
	slog.Info(fmt.Sprintf("Alert webhook: POST http://0.0.0.0:%d/alert", a.cfg.Port))
	a.goLoop("http server", func() error { return serveErr(a.server.Serve(ln)) })
	go func() { // TS awaited app.start(): the line, like /health's 200, waits for the first connection
		select {
		case <-a.ext.Slack.Ready():
			slog.Info("Slack app started in Socket Mode")
		case <-a.runCtx.Done():
		}
	}()
	a.goLoop("slack socket mode", func() error { return a.ext.Slack.Run(a.runCtx, a.app) })
	if a.cfg.Incidents.Enabled { // TS: the checks live in Postgres; no DB, no schedule
		a.goLoop("verification poller", func() error { a.flow.Poll(a.pollCtx); return nil })
	}
	a.goLoop("digest", func() error { a.digest.Run(a.pollCtx); return nil })        // logs its own "off" reasons
	a.goLoop("host-watch", func() error { a.hostWatch.Run(a.pollCtx); return nil }) // likewise
	a.goLoop("resume", func() error { a.resumer.Run(a.resumeCtx); return nil })
	a.loops.Wait()
	a.fatalMu.Lock()
	defer a.fatalMu.Unlock()
	return a.fatal
}

// goLoop runs one loop in the wait group; an error or a panic is fatal: every loop is halted.
func (a *Agent) goLoop(name string, f func() error) {
	a.loops.Add(1)
	go func() {
		defer a.loops.Done()
		err := slack.Guard(context.Background(), name, f)
		if err != nil {
			slog.Error("[" + name + "] stopped: " + err.Error())
			a.halt(fmt.Errorf("%s: %w", name, err))
		}
	}()
}

// cancelLoops is Shutdown's first step: the run, resume and poll contexts end (nothing waits for them).
func (a *Agent) cancelLoops() {
	a.stopping.Store(true)
	a.cancelRun()
	a.cancelResume()
	a.cancelPoll()
}

// halt stops every loop at once, the HTTP server too; err (the first one kept) is what Run returns.
func (a *Agent) halt(err error) {
	a.fatalMu.Lock()
	if a.fatal == nil {
		a.fatal = err
	}
	a.fatalMu.Unlock()
	a.cancelLoops()
	ctx, cancel := context.WithTimeout(context.Background(), haltTimeout)
	defer cancel()
	_ = a.server.Shutdown(ctx)
}

// closeClients closes what Build opened, in Shutdown's order (closers). Build calls it when it fails.
func (a *Agent) closeClients() {
	for _, c := range a.closers() {
		c.run()
	}
}

// reconcileAndPrune is the other half of TS's verification tick (Flow.AfterTick): the missed-resolved
// sweep, its posts and dedup releases, then trace retention; each in its own guard, as TS's own try.
func (a *Agent) reconcileAndPrune(ctx context.Context) {
	_ = slack.Guard(ctx, "incident reconcile", func() error { a.router.ReconcileOnce(ctx, *a.lifecycle); return nil })
	_ = slack.Guard(ctx, "trace retention", func() error {
		if n := a.traceStore.Prune(ctx); n > 0 {
			slog.InfoContext(ctx, fmt.Sprintf("[trace] pruned %d event(s) past retention", n))
		}
		return nil
	})
	a.pruneSignIn(ctx)
}

// throttleKeep is how long a throttle row stays: far past the 10 min window, so no live one is deleted.
const throttleKeep = 24 * time.Hour

// pruneSignIn deletes old sign-in records, each in its own guard: an error (a deadlock too) is logged and
// retried next tick. Without Postgres there is nothing to prune.
func (a *Agent) pruneSignIn(ctx context.Context) {
	if a.pruneThrottle == nil || a.pruneSessions == nil {
		return
	}
	now := a.now()
	for _, p := range []struct {
		what string
		fn   func(context.Context, time.Time) (int64, error)
		at   time.Time
	}{{"throttle", a.pruneThrottle, now.Add(-throttleKeep)}, {"sessions", a.pruneSessions, now}} {
		_ = slack.Guard(ctx, "prune sign-in "+p.what, func() error {
			n, err := p.fn(ctx, p.at)
			if err != nil {
				slog.WarnContext(ctx, "[users] prune "+p.what+" failed, retrying next tick: "+err.Error())
			} else if n > 0 {
				slog.InfoContext(ctx, fmt.Sprintf("[users] pruned %d %s row(s)", n, p.what))
			}
			return nil
		})
	}
}

// healthDigest is TS healthDigest: built from data on the local cluster, no LLM.
func (a *Agent) healthDigest(ctx context.Context, now time.Time) (string, error) {
	d := digest.CollectDigest(ctx, digest.Deps{Hosts: hostSource{a.vmStore}, Incidents: a.digests,
		Tools: localTools{a}, TimeZone: a.cfg.Digest.TimeZone, Now: now})
	return digest.RenderDigest(d), nil
}

// hostSource is vm_hosts + vm_host_history as the digest reads them; a node is a Kubernetes one when its
// snapshot shows the kubepods cgroup (TS: typeof snapshot.kubepodsMemoryBytes === "number").
type hostSource struct{ s *vm.Store }

func (h hostSource) Hosts(ctx context.Context) ([]digest.HostInfo, error) {
	rows, err := h.s.Hosts(ctx)
	out := make([]digest.HostInfo, len(rows))
	for i, r := range rows {
		_, k8s := r.Snapshot["kubepodsMemoryBytes"].(float64)
		out[i] = digest.HostInfo{Name: r.Name, Kubernetes: k8s}
		if r.Node != nil {
			out[i].Node = *r.Node
		}
	}
	return out, err
}

func (h hostSource) History(ctx context.Context, name string, hours int) ([]vm.StoredPoint, error) {
	return h.s.History(ctx, name, hours)
}

// localTools is TS clusterTool(null, …): work with no thread reads the local cluster in strict mode.
type localTools struct{ a *Agent }

func (l localTools) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if reg := l.a.reg; reg.Strict {
		var local *string // no local cluster: no Kubernetes, as TS withCluster(null)
		if reg.Local != "" {
			local = &reg.Local
		}
		ctx = cluster.WithCluster(ctx, local)
	}
	return l.a.tools.CallTool(ctx, name, args)
}
