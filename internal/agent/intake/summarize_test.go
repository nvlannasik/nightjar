package intake

import (
	"context"
	"strings"
	"testing"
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
