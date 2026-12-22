package app

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// ledger records, in order, what the live work and the shutdown steps did, and every close that came
// while some work still held that client.
type ledger struct {
	mu     sync.Mutex
	events []string
	inUse  map[string]int
	bad    []string
}

func (l *ledger) add(e string) { l.mu.Lock(); defer l.mu.Unlock(); l.events = append(l.events, e) }

// hold marks clients in use by one piece of work; finish releases them and records the work's end.
func (l *ledger) hold(work string, clients ...string) (finish func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range clients {
		l.inUse[c]++
	}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, c := range clients {
			l.inUse[c]--
		}
		l.events = append(l.events, work)
	}
}

func (l *ledger) closer(name string) step {
	return step{name, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if n := l.inUse[name]; n > 0 {
			l.bad = append(l.bad, fmt.Sprintf("%s closed while %d piece(s) of work still used it", name, n))
		}
		l.events = append(l.events, "close "+name)
	}}
}

func (l *ledger) at(e string) int { l.mu.Lock(); defer l.mu.Unlock(); return slices.Index(l.events, e) }

var closeOrder = []string{"sqs dispatcher", "mcp", "mcp dispatcher", "cache", "api pool", "pool"}

// live is SIGTERM's worst moment: an alert investigation blocked on the model (only the drain stops it),
// an approved write (remediation.Execute runs on its own ctx, never the drain's) and a poll tick in
// progress (Poll finishes a started pass on WithoutCancel). The drain and its notifier are the real
// ones, over a Valkey (miniredis), so a cut investigation really leaves its resume job.
type live struct {
	l                    *ledger
	sl                   *slackx.Fake
	mr                   *miniredis.Miniredis
	work                 *slack.InFlightWork[slack.Accepted]
	notifier             *slack.CutNotifier
	routing, router, app sync.WaitGroup
	loops                sync.WaitGroup
	pollCtx              context.Context
	cancelPoll           context.CancelFunc
	writeDone, tickDone  chan struct{} // close to let the write / the tick finish
	serverStopped        chan struct{} // the fake server closes it: routing finishes only after
}

func newLive(t *testing.T) *live {
	t.Helper()
	mr := miniredis.RunT(t)
	port, _ := strconv.Atoi(mr.Port())
	c, err := cache.New(context.Background(), cache.Config{Host: mr.Host(), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	w := &live{l: &ledger{inUse: map[string]int{}}, sl: &slackx.Fake{}, mr: mr, work: slack.NewInFlightWork[slack.Accepted](),
		writeDone: make(chan struct{}), tickDone: make(chan struct{}), serverStopped: make(chan struct{})}
	w.notifier = &slack.CutNotifier{Poster: w.sl, Resume: alerts.NewResumeQueue(c), InFlight: alerts.NewInFlight(c)}
	w.work.Timer = func(time.Duration) (<-chan time.Time, func()) { return time.After(150 * time.Millisecond), func() {} }
	w.pollCtx, w.cancelPoll = context.WithCancel(context.Background())
	w.start()
	return w
}

func (w *live) start() {
	w.routing.Add(1) // a webhook still routing when the signal lands
	go func() { defer w.routing.Done(); <-w.serverStopped; w.l.add("routing finished") }()

	w.router.Add(1)
	accepted := w.work.Track(slack.Accepted{Channel: "C-ALERTS", ThreadTs: "1.1", Kind: slack.KindAlert,
		Resume: &alerts.ResumeJob{Channel: "C-ALERTS", ThreadTs: "1.1", IssueText: "KubePodCrashLooping"}})
	turn, stop := slack.TurnCtx(context.Background(), w.work.Ctx())
	inv := w.l.hold("investigation cut", "mcp", "sqs dispatcher", "pool")
	go func() {
		defer w.router.Done()
		defer stop()
		defer accepted()
		<-turn.Done() // the model never answers: only the drain's end stops it
		inv()
	}()

	w.app.Add(1)
	write := w.l.hold("write finished", "sqs dispatcher", "pool") // an open_pr waiting for its reply
	go func() { defer w.app.Done(); <-w.writeDone; write() }()

	w.loops.Add(1)
	tick := w.l.hold("tick finished", "pool", "mcp")
	go func() { defer w.loops.Done(); <-w.tickDone; tick(); <-w.pollCtx.Done() }()
}

func (w *live) stopper() stopper {
	l := w.l
	var closes []step
	for _, n := range closeOrder {
		closes = append(closes, l.closer(n))
	}
	return stopper{
		cancel: func() { l.add("cancel"); w.cancelPoll() },
		cutoff: func() { l.add("cutoff") },
		server: func(context.Context) error { l.add("http server"); close(w.serverStopped); return nil },
		waitRouting: func(ctx context.Context) bool {
			done := make(chan struct{})
			go func() { w.routing.Wait(); close(done) }()
			select {
			case <-done:
				return true
			case <-ctx.Done():
				return false
			}
		},
		drain:      w.work.Drain,
		notify:     func(ctx context.Context, cut []slack.Accepted) { l.add("notify"); w.notifier.Notify(ctx, cut) },
		routerWait: w.router.Wait, appWait: w.app.Wait, loopsWait: w.loops.Wait,
		recorder: func() { l.add("recorder drained") },
		closes:   closes,
	}
}

// keptForTheNextPod: the cut investigation's job is in the resume queue and its thread was told so.
func (w *live) keptForTheNextPod(t *testing.T) {
	t.Helper()
	if !w.mr.Exists("resume:1.1") {
		t.Errorf("no resume job for the cut investigation (keys %v)", w.mr.Keys())
	}
	for _, c := range w.sl.Calls() {
		if c.ThreadTS == "1.1" && c.Text == slack.ResumeNotice {
			return
		}
	}
	t.Errorf("thread 1.1 was not told its investigation resumes: %+v", w.sl.Calls())
}

// Review Focus 1: SIGTERM with an investigation, an approved write and a poll tick all in flight.
func TestShutdownOrderNeverClosesUnderLiveWork(t *testing.T) {
	t.Run("everything finishes or is cut, then the clients close", func(t *testing.T) {
		w := newLive(t)
		time.AfterFunc(300*time.Millisecond, func() { close(w.writeDone) }) // outlives the drain
		time.AfterFunc(80*time.Millisecond, func() { close(w.tickDone) })
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := w.stopper().run(ctx); err != nil {
			t.Fatalf("Shutdown = %v, want nil: nothing outlived the deadline", err)
		}
		l := w.l
		if l.at("cancel") != 0 {
			t.Errorf("the loops were not cancelled first: %v", l.events)
		}
		for _, pair := range [][2]string{{"cancel", "http server"}, {"http server", "routing finished"}, {"routing finished", "notify"}} {
			if a, b := l.at(pair[0]), l.at(pair[1]); a < 0 || b < 0 || a > b {
				t.Errorf("%q must come before %q: %v", pair[0], pair[1], l.events)
			}
		}
		for _, work := range []string{"investigation cut", "write finished", "tick finished"} {
			if a, b := l.at(work), l.at("recorder drained"); a < 0 || a > b {
				t.Errorf("%q must happen before the recorder drains: %v", work, l.events)
			}
		}
		closedInOrder(t, l, l.at("recorder drained"))
		if len(l.bad) > 0 {
			t.Errorf("a client closed under live work: %v", l.bad)
		}
		w.keptForTheNextPod(t)
	})

	t.Run("a step that never returns is abandoned at the deadline, and no client is closed under it", func(t *testing.T) {
		w := newLive(t)
		t.Cleanup(func() { close(w.writeDone) }) // the write never finishes while Shutdown waits
		close(w.tickDone)
		l := captureLogs(t)
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		began := time.Now()
		err := w.stopper().run(ctx)
		if took := time.Since(began); took > time.Second {
			t.Errorf("Shutdown took %v past a 400ms deadline", took)
		}
		if err == nil || !strings.Contains(err.Error(), "approved writes") {
			t.Errorf("Shutdown = %v, want the abandoned step named", err)
		}
		if !l.has("[shutdown] deadline passed while waiting for Slack handlers and approved writes") {
			t.Errorf("no log naming the abandoned step:\n%s", l.buf.String())
		}
		if w.l.at("write finished") >= 0 || w.l.at("recorder drained") >= 0 {
			t.Errorf("the abandoned step or one after it ran to the end: %v", w.l.events)
		}
		// The abandoned write still holds the dispatcher and the pool: closing them would fail its open_pr
		// (row failed, "PR not opened") while the worker may still open it, and pool.Close would block exit.
		// Process exit releases them; the row stays executing for the sweeper.
		for _, n := range closeOrder {
			if i := w.l.at("close " + n); i >= 0 {
				t.Errorf("%s closed after an abandon: %v", n, w.l.events)
			}
		}
		if len(w.l.bad) > 0 {
			t.Errorf("a client closed under abandoned work: %v", w.l.bad)
		}
		w.keptForTheNextPod(t)
	})
}

// closedInOrder: every client closed, after `after`, in the 3e order.
func closedInOrder(t *testing.T, l *ledger, after int) {
	t.Helper()
	prev := after
	for _, n := range closeOrder {
		i := l.at("close " + n)
		if i < 0 || i < prev {
			t.Errorf("close %s at %d, want after %d: %v", n, i, prev, l.events)
		}
		prev = i
	}
}

// I2: an afterStore still running when the deadline nears (it may take INVESTIGATION_TIMEOUT, 300 s) is
// cut at the deadline minus the margin, so it ends through its own ctx and Shutdown is not abandoned.
func TestShutdownCutsAfterStoreBeforeTheDeadline(t *testing.T) {
	cutoff, cut := context.WithCancel(context.Background())
	defer cut()
	s := stopper{cancel: func() {}, cutoff: cut, server: func(context.Context) error { return nil },
		waitRouting: func(context.Context) bool { return true }, drain: func(time.Duration) []slack.Accepted { return nil },
		notify:     func(context.Context, []slack.Accepted) {},
		routerWait: func() { <-cutoff.Done() }, // a proposal after the store, still running
		appWait:    func() {}, loopsWait: func() {}, recorder: func() {}}
	ctx, cancel := context.WithTimeout(context.Background(), cutoffMargin+300*time.Millisecond)
	defer cancel()
	began := time.Now()
	if err := s.run(ctx); err != nil {
		t.Fatalf("Shutdown = %v: the capped afterStore should have ended through its own ctx", err)
	}
	if took := time.Since(began); took < 250*time.Millisecond || took > 3*time.Second {
		t.Errorf("afterStore was cut %v after shutdown began, want about 300ms (the deadline minus %v)", took, cutoffMargin)
	}
}

// The real wiring: Shutdown stops a running agent, Run returns, the port is released, the alert worker's
// cutoff is the one Shutdown ends, and the clients close in the 3e order.
func TestShutdownStopsARunningAgent(t *testing.T) {
	srv := fakeMCP(t)
	port := closedPort(t)
	a := build(t, env(t, srv.URL, map[string]string{"PORT": port}), external(&slackx.Fake{}))
	ran := make(chan error, 1)
	go func() { ran <- a.Run(context.Background()) }()
	health := "http://127.0.0.1:" + port + "/health"
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if r, err := http.Get(health); err == nil {
			_ = r.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent never served /health")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // under the margin: the cutoff ends at once
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
	select {
	case err := <-ran:
		if err != nil {
			t.Errorf("Run = %v after Shutdown, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after Shutdown")
	}
	if r, err := http.Get(health); err == nil {
		_ = r.Body.Close()
		t.Error("the agent still serves after Shutdown")
	}
	wk, ok := a.router.Investigator.(*intake.Worker)
	if !ok || wk.Cutoff == nil {
		t.Fatal("the alert worker has no Cutoff")
	}
	select {
	case <-wk.Cutoff.Done():
	case <-time.After(2 * time.Second):
		t.Error("the alert worker's Cutoff is not the ctx Shutdown ends")
	}
	var names []string
	for _, c := range a.closers() {
		names = append(names, c.name)
	}
	if !slices.Equal(names, closeOrder) {
		t.Errorf("closers = %v, want %v", names, closeOrder)
	}
}
