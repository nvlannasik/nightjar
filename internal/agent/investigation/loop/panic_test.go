package loop

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// A panic in a tool round outside every per-call recover must not unwind Investigate: it returns an
// error and the stored thread has no unanswered tool_use.
func TestInvestigatePanicReturnsErrorAndClosesToolUse(t *testing.T) {
	r := newRig(t, use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "a"})), say(finalText))
	r.Inv.testRound = func() { panic("round blew up") }
	_, err := r.Inv.Investigate(context.Background(), "th", "q", InvestigateOptions{Mode: ModeAlert})
	if err == nil || !strings.Contains(err.Error(), "round blew up") {
		t.Fatalf("err %v", err)
	}
	r.assertAllPaired(t, "th")
	h, _ := r.Mem.Get(context.Background(), "th")
	if last := h[len(h)-1]; last.Role != "user" || len(last.Content.Blocks) != 1 || last.Content.Blocks[0].ToolUseID != "a" {
		t.Errorf("last message %+v", last)
	}
}

// A panic in a delegate's goroutine before its old recover point (the clock read) is still recovered.
func TestDelegatePanicBeforeRunIsRecovered(t *testing.T) {
	r := newDelegating(t, 2, nil)
	r.Inv.d.Now = func() time.Time { panic("clock") }
	d := &delegation{i: r.Inv, cfg: config.Subagents{MaxFanout: 2}}
	block, saw := d.one(context.Background(), &RunCtx{ThreadID: "th"}, delegateCall("d1", "the db is down"), 1, time.Now())
	if saw || block.ToolUseID != "d1" || !strings.Contains(block.Content, "failed (clock)") {
		t.Errorf("block %+v saw %v", block, saw)
	}
}

const clockRCA = "*🔴 Severity:* `critical`\n\n*⚡ TL;DR*\n- worker crashloops\n\n*🎯 Root Cause*\nworker exits at start\n\n" +
	"*🔧 Recommended Actions*\n1. *Immediate:* run `systemctl restart etcd` on master2-vm\n2. check deployment `sample-apps/ghost-worker`\n\n*📊 Confidence:* `Medium`"

// answerPastDeadline runs a one-round investigation whose answer turn takes the run's clock past (or
// not past) the deadline, and returns the answer and the recorded gates.
func answerPastDeadline(t *testing.T, past bool) (string, []string) {
	t.Helper()
	var r *rig
	r = newRig(t, use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "a"})),
		func([]wire.Message, []wire.ToolDefinition) llm.Response {
			if past {
				r.advance(6 * time.Minute)
			}
			return say(clockRCA)(nil, nil)
		}, say(clockRCA), say(clockRCA), say(clockRCA))
	got, err := r.Inv.Investigate(context.Background(), "th", "q", InvestigateOptions{Mode: ModeAlert, Grounding: "alert: worker crashloops"})
	if err != nil {
		t.Fatal(err)
	}
	return got, r.Sink.gates()
}

// Past the deadline the grounding and advice rounds are skipped on the run's clock (Deps.Now), not the
// wall clock: the answer leaves with the unsafe-advice footer instead of buying another round.
func TestGatesReadTheRunsClockForTheDeadline(t *testing.T) {
	_, g := answerPastDeadline(t, false)
	if !contains(g, "grounding:nudge") {
		t.Fatalf("control: the fixture must buy a grounding round on time, gates %v", g)
	}
	got, g := answerPastDeadline(t, true)
	if contains(g, "grounding:nudge") || contains(g, "unsafe-advice:nudge") || !contains(g, "unsafe-advice:footer") {
		t.Errorf("gates %v", g)
	}
	if !strings.Contains(got, "Not to be done") {
		t.Errorf("answer lacks the footer: %q", got)
	}
}
