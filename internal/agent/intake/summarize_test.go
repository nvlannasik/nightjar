package intake

import (
	"context"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// The headline step is the last one after the store: after the proposal, and also for an answer that
// asked for input (which makes no proposal), never when nothing was stored.
func TestTheHeadlineStepRunsLastAndAlsoWhenTheAnswerAskedForInput(t *testing.T) {
	for _, tc := range []struct {
		name, ask string
		proposals int
	}{{"concluded", "", 1}, {"asked for input", "\n\nCan you confirm which namespace this is?", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(newWorld(t))
			var order []string
			g.wk.Proposer = proposerFunc(func(context.Context) { order = append(order, "proposal") })
			g.wk.Summarize = func(_ context.Context, id int64) error {
				order = append(order, "summary")
				if id != 42 {
					t.Errorf("incident %d", id)
				}
				return nil
			}
			g.run.answer = realAnswer(t) + tc.ask
			g.start(plainJob())
			want := strings.Repeat("proposal ", tc.proposals) + "summary"
			if got := strings.Join(order, " "); got != want {
				t.Errorf("order %q, want %q", got, want)
			}
		})
	}
}

func TestNoHeadlineStepWhenNothingWasStored(t *testing.T) {
	g := newRig(newWorld(t))
	g.inc.storeErr = context.DeadlineExceeded
	called := false
	g.wk.Summarize = func(context.Context, int64) error { called = true; return nil }
	g.start(plainJob())
	if called {
		t.Error("a summary for an incident that was never stored")
	}
}

// A panic in the headline step costs the headline: the turn ends as it would without the step (same
// posts, the incident stored).
func TestAPanicInTheHeadlineStepChangesNothingElse(t *testing.T) {
	run := func(summarize func(context.Context, int64) error) ([]slackx.Call, int) {
		w := newWorld(t)
		g := newRig(w)
		g.wk.Summarize = summarize
		g.start(plainJob())
		return w.poster.Calls(), len(g.inc.stored)
	}
	want, wantStored := run(nil)
	got, stored := run(func(context.Context, int64) error { panic("boom") })
	if stored != wantStored || stored != 1 || len(got) != len(want) {
		t.Fatalf("stored %d (want %d), %d posts (want %d)", stored, wantStored, len(got), len(want))
	}
	for i := range got {
		if got[i].Text != want[i].Text {
			t.Errorf("post %d differs: %q", i, got[i].Text)
		}
	}
}

// A question from the dashboard needs the thread's channel while the first investigation still runs (or has
// failed): the run notes it before the model is called, beside the cluster binding.
func TestTheAlertRunNotesTheThreadsChannelBeforeTheModelIsCalled(t *testing.T) {
	g := newRig(newWorld(t))
	var during []string
	g.run.do = func(context.Context, loop.InvestigateOptions) {
		g.mem.mu.Lock()
		during = append(during, g.mem.channels...)
		g.mem.mu.Unlock()
	}
	g.run.answer = "no rca"
	g.start(plainJob())
	if len(during) != 1 || during[0] != "7.7=C-ALERTS" {
		t.Errorf("channels noted when the model was asked: %v", during)
	}
}
