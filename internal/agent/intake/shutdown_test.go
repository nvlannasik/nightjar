package intake

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// gatedStore holds routing inside its open-incident read until the test lets it go.
type gatedStore struct {
	*fakeStore
	in, out chan struct{}
}

func (g gatedStore) OpenForGroup(c context.Context, l map[string]string, h int) (*incidents.GroupIncident, error) {
	close(g.in)
	<-g.out
	return g.fakeStore.OpenForGroup(c, l, h)
}

func dedupKeys(w *world) []string {
	var out []string
	for _, k := range w.mr.Keys() {
		if strings.HasPrefix(k, "dedup:") {
			out = append(out, k)
		}
	}
	return out
}

// I1: routing that started before the drain and finishes after it posts nothing and releases the
// claim. The drain has passed: a run registered now would be cut at once with no notice and no resume
// job, and its claim would suppress the group for 12 h. The next Alertmanager repeat, on the next pod,
// investigates it.
func TestRoutingThatOutlivesTheDrainPostsNothingAndReleasesTheClaim(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	work := slack.NewInFlightWork[slack.Accepted]()
	g.r.Work = work
	gate := gatedStore{fakeStore: w.store, in: make(chan struct{}), out: make(chan struct{})}
	g.r.Store = gate
	if rec := post(g.r.Handler(), "", body); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	<-gate.in // routing is under way, past the claim
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if g.r.WaitRouting(gone) {
		t.Fatal("WaitRouting reported routing done while it was still running")
	}
	if cut := work.Drain(0); len(cut) != 0 {
		t.Fatalf("nothing was tracked yet, cut = %+v", cut)
	}
	close(gate.out)
	if !g.r.WaitRouting(ctx) {
		t.Fatal("WaitRouting")
	}
	waitOrFail(t, "routing", g.r.Wait)
	if got := w.texts(); len(got) != 0 {
		t.Errorf("posts = %q: nothing may be posted after the drain", got)
	}
	if keys := dedupKeys(w); len(keys) != 0 {
		t.Errorf("the dedup claim %q is still held", keys)
	}
	if len(g.r.Unstored().Snapshot()) != 0 || len(g.r.InFlight.Remote(ctx)) != 0 {
		t.Fatal("a run was registered after the drain")
	}
}

// I3's nil rule: a nil semaphore is unbounded here as in the Slack app; it used to be dereferenced
// inside the queued turn, outside any Guard, and the pod died with the claim held.
func TestANilSemaphoreIsUnbounded(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	g.r.Sem = nil
	g.start(plainJob())
	if g.run.calls() != 1 {
		t.Fatalf("ran %d times", g.run.calls())
	}
	g.r.followUp(ctx, "C1", "100.1", "q", "A")
	g.r.Wait()
	if len(w.fu.questions) != 1 {
		t.Fatalf("follow-up %+v", w.fu.questions)
	}
}

// M6: the drain's budget ends between the posted answer and the store. The answer is in the thread, so
// the run is no work the drain could lose: no "no RCA was posted" notice under it and no resume job for a
// second RCA, and the store (MarkRcaSent with it) still lands, on a ctx the drain does not cancel.
func TestACutAfterThePostedAnswerStillStoresAndIsNoCut(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	work := slack.NewInFlightWork[slack.Accepted]()
	now := make(chan time.Time)
	close(now) // the budget is already over when Drain looks
	work.Timer = func(time.Duration) (<-chan time.Time, func()) { return now, func() {} }
	g.r.Work = work
	var cut []slack.Accepted
	storeCut := false
	g.inc.onStore = func(c context.Context) {
		cut = work.Drain(40 * time.Second)
		select { // a negative check: a store ctx the drain cancels ends here at once
		case <-c.Done():
			storeCut = true
		case <-time.After(200 * time.Millisecond):
		}
	}
	g.start(plainJob())
	if len(cut) != 0 {
		t.Errorf("cut %+v: the answer was posted, the drain must not say no RCA was posted", cut)
	}
	if storeCut {
		t.Error("the store ran on the drain's ctx: a cut after the post loses the incident row")
	}
	if len(g.inc.stored) != 1 || len(g.mem.sent) != 1 {
		t.Errorf("stored %d, marked sent %d", len(g.inc.stored), len(g.mem.sent))
	}
}

// ctxRecPoster records ctx.Err() at the moment of each Post once armed: slackx.Fake ignores its ctx.
type ctxRecPoster struct {
	slackx.Poster
	armed *atomic.Bool
	mu    sync.Mutex
	errs  []error
}

func (p *ctxRecPoster) Post(c context.Context, m slackx.Message) (string, error) {
	if p.armed.Load() {
		p.mu.Lock()
		p.errs = append(p.errs, c.Err())
		p.mu.Unlock()
	}
	return p.Poster.Post(c, m)
}

// ctxProposer records ctx.Err() at call time.
type ctxProposer struct {
	mu   sync.Mutex
	errs []error
}

func (p *ctxProposer) Propose(c context.Context, _ Proposal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.errs = append(p.errs, c.Err())
}

// N1: the drain ends while the store runs, with nothing else tracked (the posted answer untracked the
// run). What follows the store (the low-confidence ping, Propose) must still see a live ctx.
func TestStepsAfterThePostedAnswerSurviveTheDrain(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	armed := new(atomic.Bool)
	cp := &ctxRecPoster{Poster: w.poster, armed: armed}
	g.r.Poster = cp
	prop := &ctxProposer{}
	g.wk.Proposer = prop
	g.run.answer = strings.Replace(realAnswer(t), "Confidence:* `High`", "Confidence:* `Low`", 1)
	work := slack.NewInFlightWork[slack.Accepted]()
	now := make(chan time.Time)
	close(now)
	work.Timer = func(time.Duration) (<-chan time.Time, func()) { return now, func() {} }
	g.r.Work = work
	g.inc.onStore = func(context.Context) {
		armed.Store(true)
		work.Drain(40 * time.Second) // nothing else tracked: it ends at once and cancels the turn ctx
	}
	g.start(plainJob())
	if len(prop.errs) != 1 || prop.errs[0] != nil {
		t.Errorf("Proposer ctx errs = %v, want one nil", prop.errs)
	}
	if len(cp.errs) == 0 {
		t.Fatal("the low-confidence ping was never posted")
	}
	for _, e := range cp.errs {
		if e != nil {
			t.Errorf("a post after the store saw ctx err %v", e)
		}
	}
}

// The steps after the store have their own budget, not what is left of the store's CleanupTimeout:
// Propose is an LLM call plus reads, and runs in normal operation too.
func TestStepsAfterTheStoreGetTheInvestigationTimeout(t *testing.T) {
	w := newWorld(t)
	g := newRig(w, func(d *WorkerDeps) { d.InvestigationTimeout = time.Minute })
	var left time.Duration
	g.wk.Proposer = proposerFunc(func(c context.Context) {
		if dl, ok := c.Deadline(); ok {
			left = time.Until(dl)
		}
	})
	g.start(plainJob())
	if left <= CleanupTimeout || left > time.Minute {
		t.Errorf("Propose had %v ahead of it, want over %v and at most 1m", left, CleanupTimeout)
	}
}

type proposerFunc func(context.Context)

func (f proposerFunc) Propose(c context.Context, _ Proposal) { f(c) }

// I2: once shutdown can wait no longer (Cutoff ends), the steps after the store end with it, whatever is
// left of their own INVESTIGATION_TIMEOUT: a proposal then stops through its own ctx, not a SIGKILL.
func TestStepsAfterTheStoreEndWithTheCutoff(t *testing.T) {
	w := newWorld(t)
	cutoff, cut := context.WithCancel(context.Background())
	defer cut()
	g := newRig(w, func(d *WorkerDeps) { d.Cutoff = cutoff })
	var ended error
	g.wk.Proposer = proposerFunc(func(c context.Context) {
		if c.Err() != nil {
			t.Errorf("Propose started on a dead ctx (%v): the cutoff has not ended yet", c.Err())
		}
		cut() // shutdown reaches its deadline minus the margin while the proposal runs
		select {
		case <-c.Done():
			ended = c.Err()
		case <-time.After(5 * time.Second):
		}
	})
	g.start(plainJob())
	if !errors.Is(ended, context.Canceled) {
		t.Errorf("Propose's ctx ended with %v, want Canceled once the cutoff ended", ended)
	}
}
