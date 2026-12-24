package app

import (
	"context"
	"errors"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/api"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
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

// The two places the decision's door is plugged in: dropping either would answer every decision 503 with every
// other test green.
func TestDecisionWiring(t *testing.T) {
	a := &Agent{tools: listingTools{}, llm: refusingLLM{}, mem: memory.New(nil), remStore: remediation.NewStore(nil), checks: remediation.NewCheckStore(nil),
		incidents: incidents.New(nil, cluster.Registry{})}
	var d api.Deps
	a.topologyDeps(&d)
	if d.Decider == nil || d.Decider() != nil {
		t.Fatal("Deps.Decider is wired and says no flow before the flow is built")
	}
	if err := a.buildRemediation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.Decider(); got == nil || got != api.FixDecider(a.flow) {
		t.Fatalf("Decider = %v, want the approval flow", got)
	}
	if a.flow.Begin == nil {
		t.Fatal("the flow has no Begin: every decision would be refused")
	}
	a.stopping.Store(true)
	if _, _, ok := a.flow.Begin(context.Background()); ok {
		t.Error("Begin accepts a decision while stopping")
	}
}

type refusingLLM struct{}

func (refusingLLM) Chat(context.Context, []wire.Message, []wire.ToolDefinition, string) (llm.Response, error) {
	return llm.Response{}, errors.New("not called")
}
