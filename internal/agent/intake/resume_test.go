package intake

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
)

func resumeJob(ts string, labels map[string]string) alerts.ResumeJob {
	return alerts.ResumeJob{Channel: "C-ALERTS", ThreadTs: ts, IssueText: "alert text", Labels: labels, NoticeTs: ts + "1",
		ChangeScope: alerts.ChangeScope{AlertAt: "2026-10-13T10:05:00.000Z", Subjects: []string{"x"}, ServiceSubjects: []string{"x"}},
		Running:     alerts.InFlightEntry{Key: IncidentKey(labels), Channel: "C-ALERTS"}, CutAt: NOW.Add(-4 * time.Minute).UnixMilli()}
}

func firingAM(labels map[string]string) string {
	return `{"groups":[{"groupLabels":{},"alerts":[{"name":"` + labels["alertname"] + `","status":"active","labels":{"namespace":"` + labels["namespace"] + `","cluster":"` + labels["cluster"] + `"}}]}]}`
}

func (g *rig) resumer() *Resumer { return &Resumer{R: g.r, Queue: alerts.NewResumeQueue(g.w.cache)} }

func TestResumeRerunsInItsOwnThreadWhileAlertmanagerStillHasItFiring(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	w.tools.am = firingAM(crash)
	alerts.NewResumeQueue(w.cache).Save(ctx, resumeJob("5.5", crash))
	var registered, mirrored bool
	g.run.do = func(c context.Context, _ loop.InvestigateOptions) {
		_, registered = g.r.Unstored().Snapshot()["5.5"]
		_, mirrored = g.r.InFlight.Remote(c)["5.5"]
	}
	g.resumer().Once(ctx)
	g.r.Wait()
	if !registered {
		t.Error("a resumed run is not registered while it runs: a re-fire would start a second investigation")
	}
	_ = mirrored // Remote lists other pods' entries only
	if got := w.texts(); len(got) < 2 || !strings.HasPrefix(got[0], "🔄 *Picking this investigation up again*") {
		t.Fatalf("texts = %q", got)
	}
	if len(g.run.threads) != 1 || g.run.threads[0] != "5.5" {
		t.Fatalf("the model ran in %v, want the cut thread 5.5", g.run.threads)
	}
	if g.run.messages[0] == "" || !strings.Contains(g.run.messages[0], "alert text") {
		t.Errorf("the job's own issue text was not used: %q", g.run.messages[0])
	}
	if len(g.r.Unstored().Snapshot()) != 0 {
		t.Error("the resumed run is still registered after it ended")
	}
}

func TestResumeUnreadableAlertmanagerStillRuns(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	w.tools.amErr = errors.New("mcp down")
	alerts.NewResumeQueue(w.cache).Save(ctx, resumeJob("5.5", crash))
	g.resumer().Once(ctx)
	g.r.Wait()
	if g.run.calls() != 1 {
		t.Fatal("a lost RCA costs more than one more run: an unreadable Alertmanager must run it")
	}
}

func TestResumeClearedGroupIsClosedWithALineAndItsDedupClaimReleased(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	w.tools.am = `{"groups":[]}`
	if !g.r.Dedup.ShouldProcess(ctx, crash) {
		t.Fatal("first claim")
	}
	alerts.NewResumeQueue(w.cache).Save(ctx, resumeJob("5.5", crash))
	g.resumer().Once(ctx)
	g.r.Wait()
	got := w.texts()
	if len(got) != 1 || !strings.HasPrefix(got[0], "✅ *Resolved while I was restarting* — "+crash["alertname"]+" is no longer firing") {
		t.Fatalf("texts = %q", got)
	}
	if g.run.calls() != 0 {
		t.Error("a cleared group was investigated again")
	}
	if !g.r.Dedup.ShouldProcess(ctx, crash) {
		t.Error("the dedup claim was not released: a re-fire would be suppressed for 12 h")
	}
}

// The DEL is the claim: two pods polling one cache, both having read the job, run it once.
func TestResumeTwoPodsClaimAJobOnce(t *testing.T) {
	w := newWorld(t)
	a, b := newRig(w), newRig(w)
	w.tools.am = firingAM(crash)
	alerts.NewResumeQueue(w.cache).Save(ctx, resumeJob("5.5", crash))
	bc := newBarrier(w.cache) // each pod's first read waits for the other's: both see the job, the DEL decides
	var wg sync.WaitGroup
	for _, g := range []*rig{a, b} {
		rs := &Resumer{R: g.r, Queue: alerts.NewResumeQueue(bc)}
		wg.Add(1)
		go func() { defer wg.Done(); rs.Once(ctx) }()
	}
	wg.Wait()
	a.r.Wait()
	b.r.Wait()
	if n := a.run.calls() + b.run.calls(); n != 1 {
		t.Fatalf("the job ran %d times, want once", n)
	}
	picked := 0
	for _, s := range w.texts() {
		if strings.HasPrefix(s, "🔄 *Picking this investigation up again*") {
			picked++
		}
	}
	if picked != 1 {
		t.Errorf("%d pick-up lines, want one", picked)
	}
}

// After 30 minutes the thread's own notice stands: nothing is left to claim.
func TestResumeAfterThirtyMinutesTheNoticeStands(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	w.tools.am = firingAM(crash)
	alerts.NewResumeQueue(w.cache).Save(ctx, resumeJob("5.5", crash))
	w.mr.FastForward(31 * time.Minute)
	g.resumer().Once(ctx)
	g.r.Wait()
	if g.run.calls() != 0 || len(w.poster.Calls()) != 0 {
		t.Fatalf("a job past its TTL ran or posted: %v", w.texts())
	}
	// and one a minute short of it is still taken
	alerts.NewResumeQueue(w.cache).Save(ctx, resumeJob("6.6", crash))
	w.mr.FastForward(29 * time.Minute)
	g.resumer().Once(ctx)
	g.r.Wait()
	if g.run.calls() != 1 {
		t.Fatal("a job inside its TTL was not taken")
	}
}

func TestResumeStoppingPodTakesNothing(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	w.tools.am = firingAM(crash)
	q := alerts.NewResumeQueue(w.cache)
	q.Save(ctx, resumeJob("5.5", crash))
	rs := g.resumer()
	rs.Stopping = func() bool { return true }
	rs.Once(ctx)
	if len(q.Claim(ctx)) != 1 {
		t.Fatal("a stopping pod claimed the job: it would be lost with the pod")
	}
}

// The poller runs once 5 s after start and then every 60 s, on an injected clock.
func TestResumePollsEveryMinute(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	w.tools.am = firingAM(crash)
	armed := make(chan time.Duration)
	fire := make(chan time.Time)
	rs := g.resumer()
	rs.Timer = func(d time.Duration) (<-chan time.Time, func()) { armed <- d; return fire, func() {} }
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { rs.Run(runCtx); close(done) }()
	if d := <-armed; d != 5*time.Second {
		t.Fatalf("first pass after %v, want 5s", d)
	}
	alerts.NewResumeQueue(w.cache).Save(ctx, resumeJob("5.5", crash))
	fire <- NOW
	if d := <-armed; d != 60*time.Second {
		t.Fatalf("next pass after %v, want 60s", d)
	}
	g.r.Wait()
	if g.run.calls() != 1 {
		t.Fatalf("the first tick ran %d jobs, want 1", g.run.calls())
	}
	alerts.NewResumeQueue(w.cache).Save(ctx, resumeJob("6.6", map[string]string{"alertname": "Other", "namespace": "kube-system"}))
	w.tools.am = firingAM(map[string]string{"alertname": "Other", "namespace": "kube-system"})
	fire <- NOW
	<-armed
	g.r.Wait()
	if g.run.calls() != 2 {
		t.Fatalf("the second tick ran %d in total, want 2", g.run.calls())
	}
	cancel()
	<-done
}
