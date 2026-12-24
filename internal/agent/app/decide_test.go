package app

import (
	"context"
	"testing"
)

// A decision that arrives while the agent stops is refused before anything else is touched: the Slack app is
// not even asked (a nil one here would panic).
func TestADecisionWhileStoppingIsRefused(t *testing.T) {
	a := &Agent{}
	a.stopping.Store(true)
	if ctx, done, ok := a.beginDecision(context.Background()); ok || ctx != nil || done != nil {
		t.Fatalf("began while stopping: %v %v %v", ctx, done != nil, ok)
	}
}

func TestNoFlowIsNoDecider(t *testing.T) {
	if d := (&Agent{}).decider(); d != nil {
		t.Fatalf("decider = %#v, want a nil interface", d)
	}
}
