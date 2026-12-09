package loop

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/subagent"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

const longLogs = "2026-12-10T10:00:00Z ERROR connection refused to orders-api:8080 after 3 retries, giving up; the request id was 7f3a and the upstream answered nothing at all for thirty seconds straight, so the caller returned a 502 to the browser and logged the failure once more for good measure"

// delegating is a rig whose Investigator has delegation on and answers each thread from its own
// script (the lead's is "th", a delegate's "th/sub-N").
type delegating struct {
	*rig
	per *byThread
}

func newDelegating(t *testing.T, fanout int, scripts map[string][]stepFn) *delegating {
	t.Helper()
	r := newRig(t)
	r.MCP.defs = append(r.MCP.defs, def("loki_query", "logs"))
	r.MCP.Do = func(_ context.Context, name string, _ map[string]any) (string, error) {
		if name == "loki_query" {
			return longLogs, nil
		}
		return `{"ok":true}`, nil
	}
	per := &byThread{scripts: map[string]*scriptLLM{}}
	for th, steps := range scripts {
		per.scripts[th] = &scriptLLM{steps: steps}
	}
	d := r.Inv.d
	d.LLM = per
	d.Config.Subagents = config.Subagents{Enabled: true, MaxFanout: fanout, ToolRounds: 3, MaxIterations: 5}
	inv, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	r.Inv = inv
	return &delegating{rig: r, per: per}
}

func (d *delegating) script(th string) *scriptLLM {
	d.per.mu.Lock()
	defer d.per.mu.Unlock()
	return d.per.scripts[th]
}

// subSays is a delegate that reads one thing and then reports (an alert-mode run with no tool round
// is nudged for evidence, as in TS).
func subSays(verdict string) []stepFn {
	return []stepFn{use(toolUse("x", "loki_query", map[string]any{"query": "{app=\"a\"}"})), say(verdict)}
}

func delegateCall(id, hyp string) wire.ContentBlock {
	return toolUse(id, DelegateTool, map[string]any{"hypothesis": hyp})
}

// resultsOf is the tool_result texts of the lead's last user message, by tool_use id.
func resultsOf(t *testing.T, r *rig, thread string) map[string]string {
	t.Helper()
	h, _ := r.Mem.Get(context.Background(), thread)
	out := map[string]string{}
	for _, m := range h {
		for _, b := range m.Content.Blocks {
			if b.Type == "tool_result" {
				out[b.ToolUseID] = b.Content
			}
		}
	}
	return out
}

func TestTheLoopsToolBudgetConstantIsTheSubagents(t *testing.T) {
	if NoToolBudget != subagent.NoToolBudget || DelegateTool != subagent.DelegateTool {
		t.Error("loop and subagent disagree on the unlimited budget or the tool name")
	}
}

func TestDelegatesRunAndTheirVerdictsComeBackInToolUseOrder(t *testing.T) {
	d := newDelegating(t, 3, map[string][]stepFn{
		"th":       {use(delegateCall("a", "the rollout regressed it"), delegateCall("b", "the upstream dependency is slow")), say(finalText)},
		"th/sub-1": subSays("SUPPORTED: rollout"),
		"th/sub-2": subSays("CONTRADICTED: memory is fine"),
	})
	got, err := d.Inv.Investigate(context.Background(), "th", "alert", InvestigateOptions{Mode: ModeAlert})
	if err != nil || got != finalText {
		t.Fatalf("got %q err %v", got, err)
	}
	res := resultsOf(t, d.rig, "th")
	if res["a"] != "[delegate: the rollout regressed it]\nSUPPORTED: rollout" || res["b"] != "[delegate: the upstream dependency is slow]\nCONTRADICTED: memory is fine" {
		t.Errorf("results %q", res)
	}
	d.assertAllPaired(t, "th")
	if n := len(d.MCP.calls()); n != 2 {
		t.Errorf("only the delegates' own tools reach the server (one each): %v", d.MCP.calls())
	}
	// A delegate starts from the marker and its hypothesis, in the delegate shape: no delegate tool, a smaller budget.
	first := d.script("th/sub-1").Reqs[0][0].Content.Text
	if !strings.Contains(first, subagent.DelegateMarker+"\nthe rollout regressed it") {
		t.Errorf("first message %q", first)
	}
	for _, tl := range d.script("th/sub-1").Tools[0] {
		if tl.Name == DelegateTool {
			t.Error("a delegate was offered delegation")
		}
	}
	// Scratch space is gone: memory, memo and playbooks of the sub-threads.
	for _, sub := range []string{"th/sub-1", "th/sub-2"} {
		if h, _ := d.Mem.Get(context.Background(), sub); len(h) != 0 {
			t.Errorf("%s memory not cleared", sub)
		}
		if d.Inv.threads.Has(sub) || len(d.Inv.memos.Settled(sub)) != 0 {
			t.Errorf("%s left a skills or memo entry", sub)
		}
	}
}

func TestLeadIsOfferedDelegationOnlyWhenUnlimitedAndTheSectionRides(t *testing.T) {
	d := newDelegating(t, 3, map[string][]stepFn{"th": {use(toolUse("x", "k8s_list_pods", map[string]any{"namespace": "p"})), say(finalText)}, "tc": {say(finalText)}})
	if _, err := d.Inv.Investigate(context.Background(), "th", "alert", InvestigateOptions{Mode: ModeAlert}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Inv.Investigate(context.Background(), "tc", "hi", conv()); err != nil {
		t.Fatal(err)
	}
	has := func(th string) bool {
		return slices.ContainsFunc(d.script(th).Tools[0], func(x wire.ToolDefinition) bool { return x.Name == DelegateTool })
	}
	if !has("th") || has("tc") {
		t.Errorf("offered: alert %v, conversation %v", has("th"), has("tc"))
	}
	if d.Inv.system != prompts.Static(true) || newRig(t).Inv.system != prompts.Static(false) {
		t.Error("the delegation section rides exactly when the flag is on")
	}
}

func TestOffMeansUnregisteredAndAHallucinatedCallIsRefused(t *testing.T) {
	r := newRig(t, use(delegateCall("a", "h"), toolUse("b", "k8s_list_pods", nil)), say(finalText))
	if _, err := r.Inv.Investigate(context.Background(), "th", "alert", InvestigateOptions{Mode: ModeAlert}); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.LLM.Tools[0], func(x wire.ToolDefinition) bool { return x.Name == DelegateTool }) {
		t.Error("the tool is registered with the flag off")
	}
	if got := resultsOf(t, r, "th")["a"]; got != delegateUnavailable {
		t.Errorf("refusal %q", got)
	}
	r.assertAllPaired(t, "th")
}

func TestDelegateRefusalsAreEachAToolResult(t *testing.T) {
	cases := []struct {
		name  string
		calls []wire.ContentBlock
		late  bool
		want  map[string]string // id -> prefix
		gate  string
	}{
		{"blank hypothesis", []wire.ContentBlock{delegateCall("a", "   ")}, false,
			map[string]string{"a": "Error: delegate_investigation needs a non-empty `hypothesis`"}, ""},
		{"missing hypothesis", []wire.ContentBlock{toolUse("a", DelegateTool, nil)}, false,
			map[string]string{"a": "Error: delegate_investigation needs a non-empty `hypothesis`"}, ""},
		{"no time left", []wire.ContentBlock{delegateCall("a", "h")}, true,
			map[string]string{"a": "Error: not enough time left in this investigation's budget to delegate."}, "delegate:refused"},
		{"past the fan-out cap", []wire.ContentBlock{delegateCall("a", "h1"), delegateCall("b", "h2"), delegateCall("c", "h3")}, false,
			map[string]string{"a": "[delegate: h1]\n", "b": "[delegate: h2]\n", "c": "Error: at most 2 hypotheses"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newDelegating(t, 2, map[string][]stepFn{
				"th": {use(c.calls...), say(finalText)}, "th/sub-1": subSays("UNPROVEN"), "th/sub-2": subSays("UNPROVEN"),
			})
			if c.late {
				// 250 s into a 300 s budget: less than the 60 s reserve is left.
				d.Now.Add(250_000)
				d.rig.Inv.d.Now = func() time.Time { return time.UnixMilli(d.Now.Load()) }
			}
			startedAt := time.UnixMilli(d.Now.Load())
			opts := InvestigateOptions{Mode: ModeAlert}
			if c.late {
				opts.Deadline = startedAt.Add(30 * time.Second)
			}
			if _, err := d.Inv.Investigate(context.Background(), "th", "alert", opts); err != nil {
				t.Fatal(err)
			}
			res := resultsOf(t, d.rig, "th")
			for id, prefix := range c.want {
				if !strings.HasPrefix(res[id], prefix) {
					t.Errorf("%s = %q, want prefix %q", id, res[id], prefix)
				}
			}
			if c.gate != "" && !slices.Contains(d.Sink.gates(), c.gate) {
				t.Errorf("gates %v lack %s", d.Sink.gates(), c.gate)
			}
			d.assertAllPaired(t, "th")
		})
	}
}

func TestADelegatesFailureIsAToolResultAndTheLeadGoesOn(t *testing.T) {
	d := newDelegating(t, 3, map[string][]stepFn{
		"th": {use(delegateCall("a", "h1"), delegateCall("b", "h2")), say(finalText)},
		"th/sub-1": {func([]wire.Message, []wire.ToolDefinition) llm.Response {
			panic("the model client blew up")
		}},
		"th/sub-2": subSays("SUPPORTED: b"),
	})
	got, err := d.Inv.Investigate(context.Background(), "th", "alert", InvestigateOptions{Mode: ModeAlert})
	if err != nil || got != finalText {
		t.Fatalf("got %q err %v", got, err)
	}
	res := resultsOf(t, d.rig, "th")
	if !strings.HasPrefix(res["a"], "Error: this delegated investigation failed (") || !strings.HasSuffix(res["a"], "Continue without it and say in your answer that this hypothesis was not tested.") {
		t.Errorf("a = %q", res["a"])
	}
	if res["b"] != "[delegate: h2]\nSUPPORTED: b" {
		t.Errorf("b = %q", res["b"])
	}
	d.assertAllPaired(t, "th")
}

func TestADelegateOfADelegateIsRefused(t *testing.T) {
	d := newDelegating(t, 3, map[string][]stepFn{
		"th":       {use(delegateCall("a", "h")), say(finalText)},
		"th/sub-1": {use(delegateCall("n", "deeper")), say("UNPROVEN")},
	})
	if _, err := d.Inv.Investigate(context.Background(), "th", "alert", InvestigateOptions{Mode: ModeAlert}); err != nil {
		t.Fatal(err)
	}
	if d.script("th/sub-1/sub-1") != nil {
		t.Error("a delegate delegated")
	}
	if got := d.script("th/sub-1").Reqs[1]; !strings.Contains(fmt.Sprint(got), delegateUnavailable) {
		t.Errorf("the nested call was not answered with the refusal: %v", got)
	}
}

// Review Focus 3, the half the lead's log-gap gate depends on: a delegate's log read is the lead's.
func TestADelegatesLogLinesReachTheLeadsLogGap(t *testing.T) {
	for _, tc := range []struct {
		name string
		logs string
		want bool
	}{{"lines", longLogs, true}, {"none", `{"streams":[],"noLogLines":true}`, false}} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDelegating(t, 3, map[string][]stepFn{
				"th/sub-1": {use(toolUse("x", "loki_query", map[string]any{"query": "{app=\"a\"}"})), say("SUPPORTED")},
			})
			d.MCP.Do = func(context.Context, string, map[string]any) (string, error) { return tc.logs, nil }
			rc := &RunCtx{ThreadID: "th", Depth: 0, MaxToolRounds: NoToolBudget, Deadline: d.Now2()}
			res, saw := d.Inv.delegates.Run(logger.WithCorrelationID(llm.WithRoute(context.Background(), llm.RouteHeavy), "th"), rc, []wire.ContentBlock{delegateCall("a", "h")})
			if saw != tc.want || len(res) != 1 {
				t.Errorf("saw=%v want %v (%v)", saw, tc.want, res)
			}
			if len(d.Inv.memos.Settled("th/sub-1")) != 0 {
				t.Error("the memo outlived the read")
			}
		})
	}
}

func (d *delegating) Now2() time.Time { return time.UnixMilli(d.Now.Load()).Add(300 * time.Second) }

func TestDelegateRunsOnLeadCluster(t *testing.T) {
	d := newDelegating(t, 3, map[string][]stepFn{
		"th":       {use(delegateCall("a", "h")), say(finalText)},
		"th/sub-1": {use(toolUse("x", "k8s_list_pods", map[string]any{"namespace": "p"})), say("SUPPORTED")},
	})
	dd := d.Inv.d
	dd.Clusters = cluster.Registry{Strict: true, Names: []string{"dev", "stg"}, Local: "dev"}
	inv, err := New(dd)
	if err != nil {
		t.Fatal(err)
	}
	var seen sync.Map
	d.MCP.Do = func(ctx context.Context, _ string, _ map[string]any) (string, error) {
		n, bound, _ := cluster.Current(ctx)
		seen.Store(logger.CorrelationID(ctx), fmt.Sprint(n, bound))
		return `{"ok":true}`, nil
	}
	stg := "stg"
	if _, err := inv.Investigate(context.Background(), "th", "alert", InvestigateOptions{Mode: ModeAlert, Cluster: &stg}); err != nil {
		t.Fatal(err)
	}
	if got, _ := seen.Load("th/sub-1"); got != "stgtrue" {
		t.Errorf("the delegate's tool ran on %v, want its lead's stg", got)
	}
	if m := d.script("th/sub-1").Reqs[0][0].Content.Text; !strings.Contains(m, "[Cluster: stg]") {
		t.Errorf("the delegate's note %q", m)
	}
}

// Review Focus 3: delegates in parallel share the memo table, the recorder, the thread skills, the
// route (and its escalation flag) and the usage store, under the race detector (CI runs -race).
// Each lead must also get each delegate's OWN verdict.
func TestParallelDelegatesRaceFree(t *testing.T) {
	const leads, subs = 6, 3
	scripts := map[string][]stepFn{}
	for l := range leads {
		th := fmt.Sprintf("th-%d", l)
		var calls []wire.ContentBlock
		for s := 1; s <= subs; s++ {
			calls = append(calls, delegateCall(fmt.Sprintf("d%d", s), fmt.Sprintf("hyp %d of %s", s, th)))
			ns := map[string]any{"namespace": fmt.Sprintf("%s-%d", th, s)}
			scripts[fmt.Sprintf("%s/sub-%d", th, s)] = []stepFn{
				use(toolUse("x", "k8s_list_pods", ns), toolUse("y", "k8s_list_pods", ns), toolUse("z", "loki_query", map[string]any{"query": th})),
				use(toolUse("w", "prometheus_query", map[string]any{"query": "up"})),
				say(fmt.Sprintf("SUPPORTED: %s sub %d", th, s)),
			}
		}
		scripts[th] = []stepFn{use(calls...), say(finalText + th)}
	}
	d := newDelegating(t, subs, scripts)
	dd := d.Inv.d
	dd.Usage = usage.New(nil)
	inv, err := New(dd)
	if err != nil {
		t.Fatal(err)
	}
	d.MCP.Do = func(_ context.Context, name string, _ map[string]any) (string, error) {
		if name == "loki_query" {
			return longLogs, nil
		}
		return `{"ok":true}`, nil
	}
	var wg sync.WaitGroup
	var escalated atomic.Int32
	for l := range leads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			th := fmt.Sprintf("th-%d", l)
			// One route context per lead, shared by its delegates through the inherited ctx.
			ctx := llm.WithRoute(context.Background(), llm.RouteLight)
			if llm.RouteOf(ctx).Escalated() {
				escalated.Add(1)
			}
			got, err := inv.Investigate(ctx, th, "alert", InvestigateOptions{Mode: ModeAlert})
			if err != nil || got != finalText+th {
				t.Errorf("%s: got %q err %v", th, got, err)
			}
			res := resultsOf(t, d.rig, th)
			for s := 1; s <= subs; s++ {
				want := fmt.Sprintf("[delegate: hyp %d of %s]\nSUPPORTED: %s sub %d", s, th, th, s)
				if got := res[fmt.Sprintf("d%d", s)]; got != want {
					t.Errorf("%s d%d = %q, want %q", th, s, got, want)
				}
			}
		}()
	}
	wg.Wait()
	// Every lead's tool_use is answered and no sub-thread was left behind.
	for l := range leads {
		th := fmt.Sprintf("th-%d", l)
		d.assertPairedThread(t, th)
		for s := 1; s <= subs; s++ {
			if inv.threads.Has(fmt.Sprintf("%s/sub-%d", th, s)) {
				t.Errorf("%s/sub-%d left its playbooks behind", th, s)
			}
		}
	}
}

func (d *delegating) assertPairedThread(t *testing.T, th string) {
	t.Helper()
	h, _ := d.Mem.Get(context.Background(), th)
	assertPaired(t, th, h)
}
