package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
)

var jobLabels = map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps"}

func plainJob() Job {
	return Job{Channel: "C-ALERTS", ThreadTs: "7.7", IssueText: "ALERT TEXT", Labels: jobLabels, NoticeTs: "7.71",
		ChangeScope: changeScopeFor("sample-apps"), Running: alerts.InFlightEntry{Key: IncidentKey(jobLabels), Channel: "C-ALERTS"}}
}

// drained is a rig whose investigations the drain tracks, and whose model blocks until cut.
func drained(t *testing.T) (*world, *rig, *slack.InFlightWork[slack.Accepted], chan struct{}, chan time.Time) {
	w := newWorld(t)
	rg := newRig(w)
	work := slack.NewInFlightWork[slack.Accepted]()
	fired := make(chan time.Time)
	work.Timer = func(time.Duration) (<-chan time.Time, func()) { return fired, func() {} }
	rg.r.Work = work
	started := make(chan struct{})
	rg.run.do = func(c context.Context, _ loop.InvestigateOptions) { close(started); <-c.Done() }
	return w, rg, work, started, fired
}

// Review Focus 3 for the alert path: the 40 s drain cuts the investigation, and exactly one resume
// notice (the job kept for the next pod) follows. No error is posted, whatever the run ended with.
func TestDrainCutsAlertInvestigationOnce(t *testing.T) {
	for name, ended := range map[string]func(ctx context.Context) error{
		"the context's own error": func(c context.Context) error { return c.Err() },
		"an error that wraps nothing": func(context.Context) error {
			return errors.New("every LLM backend I could use failed: context canceled")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, rg, work, started, fired := drained(t)
			rg.run.err = nil
			rg.run.do = func(c context.Context, _ loop.InvestigateOptions) { close(started); <-c.Done(); rg.run.err = ended(c) }
			rg.r.Register(ctx, plainJob())
			rg.wk.Investigate(context.WithoutCancel(ctx), plainJob())
			<-started
			res := make(chan []slack.Accepted)
			go func() { res <- work.Drain(40 * time.Second) }()
			fired <- time.Now()
			cut := <-res
			waitOrFail(t, "the investigation", rg.r.Wait)
			if len(cut) != 1 || cut[0].Kind != slack.KindAlert || cut[0].ThreadTs != "7.7" || cut[0].Resume == nil || cut[0].Resume.ThreadTs != "7.7" {
				t.Fatalf("cut = %+v, want the alert once, with its resume job", cut)
			}
			n := slack.CutNotifier{Poster: w.poster, Resume: alerts.NewResumeQueue(w.cache), InFlight: rg.r.InFlight, Forget: rg.r.Forget}
			n.Notify(context.Background(), cut)
			var texts []string
			for _, c := range w.poster.Of("post") {
				texts = append(texts, c.Text)
			}
			if len(texts) != 1 || texts[0] != slack.ResumeNotice {
				t.Fatalf("posts = %q, want the resume notice and nothing else", texts)
			}
			if got := alerts.NewResumeQueue(w.cache).Claim(ctx); len(got) != 1 || got[0].ThreadTs != "7.7" {
				t.Fatalf("the next pod finds %+v", got)
			}
			if len(rg.inc.stored) != 0 || len(rg.r.Unstored().Snapshot()) != 0 {
				t.Error("a cut run stored an incident or stayed registered")
			}
		})
	}
}

// A timeout is not a cut: the turn ctx is live, so the failure is told to the thread, in TS's words.
func TestADeadlineThatIsNotACutIsPostedAsAnError(t *testing.T) {
	w := newWorld(t)
	rg := newRig(w)
	rg.run.err = fmt.Errorf("llm: %w", context.DeadlineExceeded)
	rg.start(plainJob())
	// TS failure.ts userFacingError for an alert, oneLine(err) being the error's message.
	want := "⚠️ *I could not investigate this alert* — an internal error: `llm: context deadline exceeded`.\n" +
		"Nothing about the alert was checked, so it still needs a look by a person.\n" +
		"Details are in the agent log."
	var posts []string
	for _, c := range w.poster.Of("post") {
		posts = append(posts, c.Text)
	}
	if len(posts) != 1 || posts[0] != want {
		t.Fatalf("posts = %q, want the user-facing error %q", posts, want)
	}
	if len(rg.inc.stored) != 0 {
		t.Error("a failed run stored an incident")
	}
}

// Finish runs on every exit: a resolve that beat the incident row closes it on store, never on failure,
// and the run is unregistered either way.
func TestFinishClosesAnEarlyResolveOnStoreAndOnlyThen(t *testing.T) {
	resolved := json.RawMessage(`[{"status":"resolved","labels":{"alertname":"SampleAppHighErrorRate","namespace":"sample-apps"},"endsAt":"2026-10-13T10:08:00Z"}]`)
	for name, fail := range map[string]bool{"stored": false, "failed": true} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			rg := newRig(w)
			w.store.addRow(jobLabels, "7.7")
			job := plainJob()
			rg.r.Register(ctx, job)
			rg.r.Unstored().Hold(IncidentKey(jobLabels), resolved)
			if fail {
				rg.run.err = errBoom
			}
			rg.wk.Investigate(context.WithoutCancel(ctx), job)
			rg.r.Wait()
			closed := false
			for _, s := range w.texts() {
				closed = closed || strings.HasPrefix(s, "✅ *Alert resolved*")
			}
			if closed == fail {
				t.Fatalf("closed = %v with failed = %v: %q", closed, fail, w.texts())
			}
			if len(rg.r.Unstored().Snapshot()) != 0 {
				t.Error("still registered")
			}
		})
	}
}

// The slot and the thread are released on every exit: a second run on the same thread, after a
// failure, still goes.
func TestASlotIsNotLeakedByAFailure(t *testing.T) {
	w := newWorld(t)
	rg := newRig(w)
	rg.r.Sem = slack.NewSemaphore(1)
	rg.run.err = errBoom
	waitOrFail(t, "the failed run", func() { rg.start(plainJob()) })
	rg.run.err = nil
	waitOrFail(t, "the run after it (a leaked slot never frees)", func() { rg.start(plainJob()) })
	if rg.run.calls() != 2 {
		t.Fatalf("ran %d times, want 2", rg.run.calls())
	}
}

// Two jobs on one thread run one after the other, in order (the in-pod FIFO).
func TestOneThreadRunsItsInvestigationsInOrder(t *testing.T) {
	w := newWorld(t)
	rg := newRig(w)
	var order []string
	rg.run.do = func(context.Context, loop.InvestigateOptions) {}
	for _, issue := range []string{"first", "second", "third"} {
		j := plainJob()
		j.IssueText = issue
		rg.wk.Investigate(context.WithoutCancel(ctx), j)
	}
	rg.r.Wait()
	for _, m := range rg.run.messages {
		order = append(order, m[strings.LastIndex(m, "\n")+1:])
	}
	if strings.Join(order, ",") != "first,second,third" {
		t.Fatalf("order = %v", order)
	}
}

// 3e's hook: called once the incident is stored, never before it, never for an answer that asked the
// human for input, and a nil Proposer is the no-op default.
func TestProposerIsCalledAfterTheStoreAndNotForAQuestion(t *testing.T) {
	w := newWorld(t)
	rg := newRig(w)
	rg.run.answer = answerOf(t, "alert-error-rate-proposal")
	rg.start(plainJob())
	if len(rg.propose.calls) != 1 {
		t.Fatalf("proposals = %d, want 1", len(rg.propose.calls))
	}
	p := rg.propose.calls[0]
	if p.IncidentID != 42 || p.ThreadTs != "7.7" || p.RCA != rg.inc.stored[0].RCA {
		t.Errorf("proposal = %+v", p)
	}

	ask := newRig(newWorld(t))
	ask.run.answer = "Could you provide the real `namespace` and `service/app` names to replace the placeholders `X` and `Y`?"
	ask.start(plainJob())
	if len(ask.propose.calls) != 0 || len(ask.inc.stored) != 1 {
		t.Errorf("a question was proposed on (%d) or not stored (%d)", len(ask.propose.calls), len(ask.inc.stored))
	}

	lost := newRig(newWorld(t))
	lost.inc.storeErr = errBoom
	lost.start(plainJob())
	if len(lost.propose.calls) != 0 {
		t.Error("proposed on an incident that was never stored")
	}

	none := newRig(newWorld(t), func(d *WorkerDeps) { d.Proposer = nil })
	none.start(plainJob()) // no panic
}
