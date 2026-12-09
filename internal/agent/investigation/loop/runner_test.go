package loop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func intp(n int) *int { return &n }

const finalText = "Nothing is wrong: the pods are running and the metrics are flat."

func TestRunAnswersAfterOneToolRound(t *testing.T) {
	r := newRig(t, use(toolUse("t1", "k8s_list_pods", map[string]any{"namespace": "a"})), say(finalText))
	got, err := r.Inv.Investigate(context.Background(), "th1", "how are the pods?", InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(3)})
	if err != nil || got != finalText {
		t.Fatalf("got %q err %v", got, err)
	}
	r.assertAllPaired(t, "th1")
	// the run was recorded once per call: the wrappers were applied exactly once
	if r.Sink.count("llm") != 2 || r.Sink.count("tool") != 1 || r.Sink.count("start") != 1 || r.Sink.count("end") != 1 {
		t.Fatalf("rows llm=%d tool=%d start=%d end=%d", r.Sink.count("llm"), r.Sink.count("tool"), r.Sink.count("start"), r.Sink.count("end"))
	}
}

// Every way a round can end must still answer every tool_use of the response that opened it.
func TestEveryExitKeepsToolPairs(t *testing.T) {
	logs := func(id, pod string) wire.ContentBlock {
		return toolUse(id, "k8s_get_pod_logs", map[string]any{"pod_name": pod, "namespace": "a"})
	}
	cases := []struct {
		name  string
		opts  InvestigateOptions
		steps []stepFn
		mcp   func(ctx context.Context, name string, args map[string]any) (string, error)
		setup func(r *rig)
		want  string // substring of the answer, "" = any
	}{
		{name: "tool error", opts: InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(5)},
			steps: []stepFn{use(toolUse("a", "k8s_list_pods", nil)), say(finalText)},
			mcp:   func(context.Context, string, map[string]any) (string, error) { return "", errors.New("boom") }, want: finalText},
		{name: "tool panics", opts: InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(5)},
			steps: []stepFn{use(toolUse("a", "k8s_list_pods", nil), toolUse("b", "prometheus_query", nil)), say(finalText)},
			mcp: func(_ context.Context, name string, _ map[string]any) (string, error) {
				if name == "k8s_list_pods" {
					panic("nil map")
				}
				return "{}", nil
			}, want: finalText},
		{name: "placeholder refused", opts: InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(5)},
			steps: []stepFn{use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "X"})), say(finalText)}, want: finalText},
		{name: "write tool blocked", opts: InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(5)},
			steps: []stepFn{use(toolUse("a", "k8s_scale", map[string]any{"replicas": 0.0})), say(finalText)}, want: finalText},
		{name: "scope lock", opts: InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(5)},
			steps: []stepFn{use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "a"})),
				use(toolUse("b", "k8s_list_pods", map[string]any{"namespace": "other"}), toolUse("c", "k8s_list_pods", map[string]any{"namespace": "a"})), say(finalText)}, want: finalText},
		{name: "log fan-out cap", opts: InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(5)},
			steps: []stepFn{use(logs("a", "p1"), logs("b", "p2"), logs("c", "p3"), toolUse("d", "k8s_list_pods", nil)), say(finalText)}, want: finalText},
		{name: "delegate refused", opts: InvestigateOptions{Mode: ModeAlert},
			steps: []stepFn{use(toolUse("a", DelegateTool, map[string]any{"hypothesis": "h"}), toolUse("b", "k8s_list_pods", nil)), say(finalText)}, want: finalText},
		{name: "tool budget then more tool_use", opts: InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(1)},
			steps: []stepFn{use(toolUse("a", "k8s_list_pods", nil)), use(toolUse("b", "k8s_list_pods", nil)), say(finalText)}, want: finalText},
		{name: "iteration ceiling, still tool_use on the last turn", opts: InvestigateOptions{Mode: ModeAlert, MaxIterations: intp(3)},
			steps: []stepFn{use(toolUse("a", "k8s_list_pods", nil)), use(toolUse("b", "k8s_list_pods", map[string]any{"namespace": "q"})), use(toolUse("c", "k8s_list_pods", map[string]any{"namespace": "z"}))},
			want:  "ran out of steps"},
		{name: "deadline, tool_use on the answer turn", opts: InvestigateOptions{Mode: ModeAlert},
			steps: []stepFn{use(toolUse("a", "k8s_list_pods", nil)), use(toolUse("b", "k8s_list_pods", map[string]any{"namespace": "q"}))},
			setup: func(r *rig) {
				r.MCP.Do = func(context.Context, string, map[string]any) (string, error) {
					r.advance(10 * time.Minute)
					return "{}", nil
				}
			}, want: "exceeded its time budget"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.steps...)
			if c.mcp != nil {
				r.MCP.Do = c.mcp
			}
			if c.setup != nil {
				c.setup(r)
			}
			got, err := r.Inv.Investigate(context.Background(), "th", "something is off in namespace a", c.opts)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, c.want) {
				t.Errorf("answer %q lacks %q", got, c.want)
			}
			r.assertAllPaired(t, "th")
			if n := r.MCP.calls(); c.name == "write tool blocked" && len(n) != 0 {
				t.Errorf("the write tool reached the server: %v", n)
			}
		})
	}
}

func TestCancelledRunKeepsToolPairsAndIsRecorded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := newRig(t, use(toolUse("a", "k8s_list_pods", nil), toolUse("b", "prometheus_query", nil)), say(finalText))
	r.MCP.Do = func(ctx context.Context, _ string, _ map[string]any) (string, error) { cancel(); return "", ctx.Err() }
	r.LLM.Err = func(ctx context.Context) error { return ctx.Err() }
	_, err := r.Inv.Investigate(ctx, "th", "q", InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(5)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	h, _ := r.Mem.Get(context.Background(), "th")
	assertPaired(t, "stored", h)
	if r.Sink.count("start") != 1 {
		t.Error("a run that errors must still be written")
	}
}

// The deadline arrives while a tool round runs: the next turn is tool-free, carries the time notice,
// and its prose is the answer. The apology is for a run with nothing gathered.
func TestDeadlineMidRoundAnswersFromEvidence(t *testing.T) {
	r := newRig(t, use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "a"})),
		func(req []wire.Message, tools []wire.ToolDefinition) llm.Response {
			if len(tools) != 0 {
				t.Errorf("the deadline turn must be tool-free, got %d tools", len(tools))
			}
			last := req[len(req)-1]
			if got := last.Content.Blocks[len(last.Content.Blocks)-1].Text; got != TimeBudgetNotice {
				t.Errorf("last block = %q, want the time notice", got)
			}
			return say(finalText)(nil, nil)
		})
	r.MCP.Do = func(context.Context, string, map[string]any) (string, error) {
		r.advance(6 * time.Minute)
		return `{"pods":3}`, nil
	}
	got, err := r.Inv.Investigate(context.Background(), "th", "why is a slow?", InvestigateOptions{Mode: ModeAlert})
	if err != nil || got != finalText {
		t.Fatalf("got %q err %v", got, err)
	}
	if g := r.Sink.gates(); !contains(g, "deadline:forced") || contains(g, "deadline:apology") {
		t.Errorf("gates %v", g)
	}
	r.assertAllPaired(t, "th")
}

func TestDeadlineWithNothingGatheredIsTheApology(t *testing.T) {
	r := newRig(t, say(finalText))
	r.advance(0)
	got, err := r.Inv.Investigate(context.Background(), "th", "q", InvestigateOptions{Mode: ModeAlert, Deadline: time.UnixMilli(r.Now.Load()).Add(-time.Second)})
	if err != nil || !strings.Contains(got, "exceeded its time budget") {
		t.Fatalf("got %q err %v", got, err)
	}
	if g := r.Sink.gates(); !contains(g, "deadline:apology") {
		t.Errorf("gates %v", g)
	}
	if r.LLM.n != 0 {
		t.Error("no LLM call may be spent past the deadline with nothing gathered")
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
