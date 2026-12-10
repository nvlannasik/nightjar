package intake

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// blockingFollowup is a follow-up turn that runs until its ctx ends, then would post its answer if
// it could (a turn the drain did not cut).
type blockingFollowup struct {
	started   chan struct{}
	poster    slackx.Poster
	cancelled bool
}

func (b *blockingFollowup) Answer(c context.Context, channel, threadTs, _ string) error {
	close(b.started)
	<-c.Done()
	b.cancelled = true
	return c.Err()
}

func waitOrFail(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never finished: its turn was not cancelled by the drain", what)
	}
}

// Review Focus 3 for the router's own turns: the shutdown drain cuts a merged alert's follow-up on
// its turn ctx, nothing is posted after the notice, and Drain reports the turn cut exactly once.
func TestDrainCutsTheFollowUpTurn(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	work := slack.NewInFlightWork[slack.Accepted]()
	fired := make(chan time.Time)
	work.Timer = func(time.Duration) (<-chan time.Time, func()) { return fired, func() {} }
	r.Track = WorkTracker{work}
	bf := &blockingFollowup{started: make(chan struct{}), poster: w.poster}
	r.Followup = bf
	r.Unstored().Set("100.1", parent())
	if ok, err := r.correlate(ctx, ccx(errorRate, serviceAlert(nil))); !ok || err != nil {
		t.Fatal(ok, err)
	}
	<-bf.started

	res := make(chan []slack.Accepted)
	go func() { res <- work.Drain(40 * time.Second) }()
	fired <- time.Now()
	cut := <-res
	if len(cut) != 1 || cut[0] != (slack.Accepted{Channel: "C1", ThreadTs: "100.1", Kind: slack.KindMention}) {
		t.Fatalf("cut = %+v, want the follow-up exactly once", cut)
	}
	waitOrFail(t, "the follow-up", r.Wait)
	if !bf.cancelled {
		t.Fatal("the turn ctx was not cancelled")
	}
	n := slack.CutNotifier{Poster: w.poster, Resume: alerts.NewResumeQueue(w.cache), InFlight: r.InFlight, Forget: r.Forget}
	n.Notify(context.Background(), cut)
	got := w.texts()
	if len(got) != 2 || !strings.HasPrefix(got[0], "🔗 *Related alert*") || got[1] != slack.RestartNotice[slack.KindMention] {
		t.Fatalf("posts = %q: the merge line, then one notice, no answer and no error", got)
	}
}

func ended(c context.Context) bool {
	select {
	case <-c.Done():
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

func TestPostmortemRunsOnTheDrainContext(t *testing.T) {
	w := newWorld(t)
	w.store.addRow(crash, "111.1").Severity = "critical"
	r := w.router()
	work := slack.NewInFlightWork[slack.Accepted]()
	r.Track = WorkTracker{work}
	saw, release := make(chan context.Context, 1), make(chan struct{})
	r.Postmortem = func(c context.Context, _, _ string, _ int64, _ string) { saw <- c; <-release }
	r.HandleResolved(ctx, crash, resolvedItems())
	c := <-saw
	if c.Err() != nil {
		t.Fatal("live before the drain")
	}
	if cut := work.Drain(0); len(cut) != 1 || cut[0].ThreadTs != "111.1" {
		t.Fatalf("the draft is thread work the drain names: %+v", cut)
	}
	if !ended(c) {
		t.Fatal("the postmortem draft's ctx must end with the drain")
	}
	close(release)
	r.Wait()
}

func TestRequestContextEndDoesNotCancelButTheDrainDoes(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	work := slack.NewInFlightWork[slack.Accepted]()
	r.Track = WorkTracker{work}
	req, cancelReq := context.WithCancel(ctx)
	c, stop := r.TurnCtx(req)
	defer stop()
	cancelReq()
	if c.Err() != nil {
		t.Fatal("the HTTP request ending must not cut background work")
	}
	work.Drain(0)
	if !ended(c) {
		t.Fatal("the drain must")
	}
}

func alertThread(t *testing.T, w *world, r *Router, idx int) string {
	t.Helper()
	jobs := w.invs[idx].all()
	return jobs[len(jobs)-1].ThreadTs
}

func assertNoDeadThreadRouting(t *testing.T, w *world, r *Router, idx, want int) {
	t.Helper()
	if _, _, ok := r.Unstored().Find(IncidentKey(crash)); ok {
		t.Fatal("a local Unstored entry survived")
	}
	r.Dedup.Clear(ctx, crash) // a resolve released the claim
	w.poster.Reset()
	r.HandleAlert(ctx, payload(crash, "firing"))
	for _, p := range w.poster.Of(slackx.MethodPost) {
		if strings.Contains(p.Text, "Fired again while this investigation is still running") {
			t.Fatalf("routed into the dead thread: %q", p.Text)
		}
	}
	if len(w.invs[idx].all()) != want {
		t.Fatalf("the later firing must be investigated, jobs = %d", len(w.invs[idx].all()))
	}
}

// An investigation that FAILS leaves no entry (TS: the `finally`).
func TestFinishAfterAFailedInvestigationLeavesNoEntry(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	ts := alertThread(t, w, r, 0)
	r.HandleResolved(ctx, crash, resolvedItems()) // held for it
	r.Finish(ctx, ts, crash, false)               // not stored: it failed
	if len(r.InFlight.Remote(ctx)) != 0 {
		t.Fatal("the inflight: mirror survived")
	}
	if len(w.poster.Of(slackx.MethodPost)) != 2 {
		t.Fatal("a failed run closes nothing")
	}
	assertNoDeadThreadRouting(t, w, r, 0, 2)
}

// An investigation the drain CUTS leaves no entry either (CutNotifier.Forget = Router.Forget).
func TestACutAlertLeavesNoEntry(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	job := w.invs[0].all()[0]
	n := slack.CutNotifier{Poster: w.poster, Resume: alerts.NewResumeQueue(w.cache), InFlight: r.InFlight, Forget: r.Forget}
	n.Notify(context.Background(), []slack.Accepted{{Channel: job.Channel, ThreadTs: job.ThreadTs, Kind: slack.KindAlert, Resume: &job}})
	if got := alerts.NewResumeQueue(w.cache).Claim(ctx); len(got) != 1 || got[0].ThreadTs != job.ThreadTs {
		t.Fatalf("the job is kept for the next pod: %+v", got)
	}
	assertNoDeadThreadRouting(t, w, r, 0, 2)
}

func TestFinishStoredClosesAHeldResolveThenUnregisters(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	ts := alertThread(t, w, r, 0)
	r.HandleResolved(ctx, crash, resolvedItems())
	w.store.addRow(crash, ts)
	r.Finish(ctx, ts, crash, true)
	if got := closedPosts(w); len(got) != 1 || got[0].ThreadTS != ts {
		t.Fatalf("closed = %+v", got)
	}
	if _, _, ok := r.Unstored().Find(IncidentKey(crash)); ok || len(r.InFlight.Remote(ctx)) != 0 {
		t.Fatal("unregistered")
	}
}

// ctxInvestigator is Task 12's shape: it returns at once, and its queued goroutine builds its own
// turn ctx from the values-only ctx it was given.
type ctxInvestigator struct {
	r      *Router
	got    chan context.Context
	routed context.Context
}

func (c *ctxInvestigator) Investigate(ctx context.Context, _ Job) {
	c.routed = ctx
	turn, _ := c.r.TurnCtx(ctx)
	c.got <- turn
}

// The investigation's turn outlives the request and the routing that started it; only the drain
// cuts it. (Round 1 gave Investigate the routing ctx, cancelled the moment routing returned.)
func TestInvestigationTurnOutlivesRoutingAndEndsWithTheDrain(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	work := slack.NewInFlightWork[slack.Accepted]()
	r.Track = WorkTracker{work}
	inv := &ctxInvestigator{r: r, got: make(chan context.Context, 1)}
	r.Investigator = inv
	if rec := post(r.Handler(), "", body); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	r.Wait() // routing is over
	turn := <-inv.got
	if turn.Err() != nil || inv.routed.Err() != nil {
		t.Fatalf("after routing: turn %v, routed %v", turn.Err(), inv.routed.Err())
	}
	work.Drain(0)
	if !ended(turn) {
		t.Fatal("the drain must cut the turn")
	}
}

// ctxPoster fires the drain from inside the thread post and waits briefly for the routing ctx.
type ctxPoster struct {
	slackx.Poster
	work *slack.InFlightWork[slack.Accepted]
	once bool
}

func (p *ctxPoster) Post(c context.Context, m slackx.Message) (string, error) {
	if !p.once {
		p.once = true
		p.work.Drain(0)
		select { // a routing ctx that is a drain ctx ends here
		case <-c.Done():
		case <-time.After(100 * time.Millisecond):
		}
		return "", &slackx.Error{Code: "channel_not_found"}
	}
	return p.Poster.Post(c, m)
}

// Routing is not a turn: a drain fired mid-routing must not stop the cleanup of a failed thread
// post, or the dedup claim stays held for 12 h and the alert is never investigated.
func TestDrainMidRoutingDoesNotLeaveTheClaimHeld(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	work := slack.NewInFlightWork[slack.Accepted]()
	r.Track = WorkTracker{work}
	r.Poster = &ctxPoster{Poster: w.poster, work: work}
	post(r.Handler(), "", body)
	r.Wait()
	for _, k := range w.mr.Keys() {
		if strings.HasPrefix(k, "dedup:") {
			t.Fatalf("the dedup claim %q is still held", k)
		}
	}
}

// The documented Finish form reads `stored` when the turn ends.
func TestFinishDeferredInAClosureSeesStoredAtExit(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	ts := alertThread(t, w, r, 0)
	r.HandleResolved(ctx, crash, resolvedItems())
	func() {
		stored := false
		defer func() { r.Finish(ctx, ts, crash, stored) }()
		w.store.addRow(crash, ts)
		stored = true
	}()
	if len(closedPosts(w)) != 1 {
		t.Fatal("the early resolve was not closed")
	}
}
