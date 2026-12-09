package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

func firstUser(t *testing.T, r *rig, thread string) string {
	t.Helper()
	h, _ := r.Mem.Get(context.Background(), thread)
	if len(h) == 0 || h[0].Role != "user" {
		t.Fatalf("history %v", h)
	}
	return h[0].Content.Text
}

func conv() InvestigateOptions {
	return InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(3)}
}

func TestNewRefusesAWindowThatCannotHoldThePrompt(t *testing.T) {
	r := newRig(t)
	bad := budget.Budget{ContextTokens: 9_000, ReserveTokens: 8_000, Smallest: "tiny", Loudest: "loud", LoudestOutput: 7_000}
	d := r.Inv.d
	d.Budget = bad
	_, err := New(d)
	want := bad.Validate(budget.EstimateTokens(r.Inv.system)).Error()
	if err == nil || err.Error() != want || !strings.Contains(err.Error(), `LLM backend "tiny" has a 9000-token window`) {
		t.Fatalf("err = %v", err)
	}
}

func TestInitCountsTheToolSchemas(t *testing.T) {
	r := newRig(t)
	// room for the prompt alone, not for 40 tools
	prompt := budget.EstimateTokens(r.Inv.system)
	d := r.Inv.d
	d.Budget = budget.Budget{ContextTokens: 8_000 + prompt + 500, ReserveTokens: 8_000, Smallest: "s", Loudest: "l", LoudestOutput: 7_000}
	var defs []wire.ToolDefinition
	for n := range 40 {
		defs = append(defs, def(fmt.Sprintf("tool_%d", n), strings.Repeat("describes what it does ", 20)))
	}
	r.MCP.defs = defs
	inv, err := New(d)
	if err != nil {
		t.Fatalf("New must pass on the prompt alone: %v", err)
	}
	if err := inv.Init(context.Background()); err == nil || !strings.Contains(err.Error(), "already exceed it") {
		t.Fatalf("Init err = %v", err)
	}
	r.MCP.defs = defs[:1]
	if err := inv.Init(context.Background()); err != nil {
		t.Fatalf("one tool fits: %v", err)
	}
}

func TestStartPayloadAndTraceOfAFailedRun(t *testing.T) {
	r := newRig(t) // no scripted turns: the first LLM call fails
	_, err := r.Inv.Investigate(context.Background(), "th", "pods?", InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(2), Namespace: "a"})
	if err == nil {
		t.Fatal("expected the LLM error")
	}
	r.Sink.mu.Lock()
	defer r.Sink.mu.Unlock()
	if len(r.Sink.rows) == 0 || r.Sink.rows[0].Kind != "start" {
		t.Fatalf("a run that errors is still written: %v", r.Sink.rows)
	}
	b, _ := json.Marshal(r.Sink.rows[0].Payload)
	var p map[string]any
	_ = json.Unmarshal(b, &p)
	for _, k := range []string{"opts", "issue", "phase", "tools", "otelTraceId", "source", "sha", "run"} {
		if _, ok := p[k]; !ok {
			t.Errorf("start payload lacks %q: %s", k, b)
		}
	}
	opts := p["opts"].(map[string]any)
	if p["phase"] != "investigate" || p["issue"] != "pods?" || p["otelTraceId"] != nil || opts["mode"] != "conversation" ||
		opts["maxToolRounds"] != float64(2) || opts["maxIterations"] != nil || opts["namespace"] != "a" || opts["trigger"] != nil || opts["depth"] != float64(0) {
		t.Errorf("payload %s", b)
	}
	if _, has := p["cluster"]; has {
		t.Error("single-cluster mode records no cluster")
	}
}

func TestRawOfferReachesMemoryNotTheAnswer(t *testing.T) {
	offer := "The deployment is crash-looping.\n[OFFER] scale `a/Deployment/web`"
	r := newRig(t, use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "a"})), say(offer))
	got, err := r.Inv.Investigate(context.Background(), "th", "what now?", conv())
	if err != nil || strings.Contains(got, "[OFFER]") {
		t.Fatalf("answer %q err %v", got, err)
	}
	h, _ := r.Mem.Get(context.Background(), "th")
	last := h[len(h)-1]
	if last.Role != "assistant" || !strings.Contains(last.Content.Blocks[0].Text, "[OFFER] scale") {
		t.Errorf("the proposal step reads the raw reply from memory: %+v", last)
	}
	if !slices.Contains(r.Sink.gates(), "offer:stripped") {
		t.Errorf("gates %v", r.Sink.gates())
	}
}

func TestApologyExitsReturnTheHeldRCA(t *testing.T) {
	held, fallback := "RCA held by grounding", "RCA with footer"
	run := func(t *testing.T, g, a *string, steps ...stepFn) string {
		r := newRig(t, steps...)
		s := NewRunState(nil)
		s.GroundingHeld, s.AdviceFallback = g, a
		rc := &RunCtx{ThreadID: "th", Mode: ModeAlert, MaxToolRounds: NoToolBudget, MaxIterations: 1, Deadline: time.UnixMilli(r.Now.Load()).Add(time.Hour),
			StartedAt: time.UnixMilli(r.Now.Load()), SystemPrompt: "s"}
		got, err := r.Inv.loop(context.Background(), &runEnv{rc: rc, s: s, all: r.MCP.defs})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// iteration ceiling: the model's last turn is another tool_use
	tu := use(toolUse("a", "k8s_list_pods", nil))
	if got := run(t, &held, &fallback, tu); got != held {
		t.Errorf("grounding hold first: %q", got)
	}
	if got := run(t, nil, &fallback, tu); got != fallback {
		t.Errorf("advice fallback: %q", got)
	}
	if got := run(t, nil, nil, tu); !strings.Contains(got, "ran out of steps") {
		t.Errorf("no hold: %q", got)
	}
}

func TestClusterNote(t *testing.T) {
	reg := cluster.Registry{Strict: true, Names: []string{"dev", "stg"}, Local: "dev"}
	stg := "stg"
	none := ""
	cases := []struct {
		name  string
		setup func(r *rig) context.Context
		o     InvestigateOptions
		want  string
		bound string // the cluster the tools run on, "-" for none
	}{
		{"alert without a label", func(*rig) context.Context { return context.Background() }, InvestigateOptions{Mode: ModeAlert}, "[Cluster: unknown]", "-"},
		{"unbound mention", func(*rig) context.Context { return context.Background() }, conv(), "[Cluster: none]", "-"},
		{"thread bound in memory", func(r *rig) context.Context {
			_ = r.Mem.SetCluster(context.Background(), "th", "stg")
			return context.Background()
		}, conv(), "[Cluster: stg]", "stg"},
		{"alert's own cluster", func(*rig) context.Context { return context.Background() }, InvestigateOptions{Mode: ModeAlert, Cluster: &stg}, "[Cluster: stg]", "stg"},
		{"explicit none beats the binding", func(r *rig) context.Context {
			_ = r.Mem.SetCluster(context.Background(), "th", "stg")
			return context.Background()
		}, InvestigateOptions{Mode: ModeAlert, Cluster: &none}, "[Cluster: unknown]", "-"},
		{"a delegate inherits its lead's", func(*rig) context.Context { return cluster.WithCluster(context.Background(), &stg) }, InvestigateOptions{Mode: ModeAlert}, "[Cluster: stg]", "stg"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, use(toolUse("a", "k8s_list_pods", nil)), say(finalText))
			d := r.Inv.d
			d.Clusters = reg
			inv, err := New(d)
			if err != nil {
				t.Fatal(err)
			}
			var saw atomic.Value
			r.LLM.Err = func(ctx context.Context) error {
				n, ok, _ := cluster.Current(ctx)
				if !ok {
					n = "-"
				}
				saw.Store(n)
				return nil
			}
			_, err = inv.Investigate(c.setup(r), "th", "pods?", c.o)
			if err != nil {
				t.Fatal(err)
			}
			if m := firstUser(t, r, "th"); !strings.Contains(m, c.want) || !strings.HasSuffix(m, "pods?") {
				t.Errorf("message %q lacks %q", m, c.want)
			}
			if saw.Load() != c.bound {
				t.Errorf("tools bound to %v, want %s", saw.Load(), c.bound)
			}
		})
	}
}

func TestVMNoteRunsWithNoCluster(t *testing.T) {
	r := newRig(t, use(toolUse("a", "k8s_list_pods", nil)), say(finalText))
	d := r.Inv.d
	d.Clusters = cluster.Registry{Strict: true, Names: []string{"dev"}, Local: "dev"}
	d.Config.VM.HostLabel = "hostname"
	inv, _ := New(d)
	var bound atomic.Bool
	r.LLM.Err = func(ctx context.Context) error {
		_, ok, set := cluster.Current(ctx)
		bound.Store(ok || !set)
		return nil
	}
	_, err := inv.Investigate(context.Background(), "th", "disk?", InvestigateOptions{Mode: ModeAlert, Trigger: "disk alert", VM: &VMTarget{Host: "vm-1", Units: []string{"nginx"}}})
	if err != nil {
		t.Fatal(err)
	}
	if m := firstUser(t, r, "th"); !strings.Contains(m, cluster.VMNote("vm-1", []string{"nginx"}, "hostname")) || strings.Contains(m, "[Cluster:") {
		t.Errorf("message %q", m)
	}
	if bound.Load() {
		t.Error("a VM incident has no cluster, and is not left unset either")
	}
}

func TestRouteAndCorrelationID(t *testing.T) {
	var gotRoute atomic.Value
	var gotCorr atomic.Value
	r := newRig(t, say(finalText))
	r.LLM.Err = func(ctx context.Context) error {
		gotRoute.Store(llm.RouteOf(ctx).Route)
		gotCorr.Store(logger.CorrelationID(ctx))
		return nil
	}
	if _, err := r.Inv.Investigate(context.Background(), "th9", "q", conv()); err != nil {
		t.Fatal(err)
	}
	if gotRoute.Load() != "heavy" || gotCorr.Load() != "th9" {
		t.Errorf("route %v correlation %v", gotRoute.Load(), gotCorr.Load())
	}
	r = newRig(t, say(finalText))
	r.LLM.Err = func(ctx context.Context) error { gotRoute.Store(llm.RouteOf(ctx).Route); return nil }
	o := conv()
	o.Route = llm.RouteLight
	_, _ = r.Inv.Investigate(context.Background(), "th", "q", o)
	if gotRoute.Load() != "light" {
		t.Errorf("route %v", gotRoute.Load())
	}
	// a delegate keeps its lead's route context (and so its escalation flag)
	lead := llm.WithRoute(context.Background(), "light")
	var same atomic.Bool
	r = newRig(t, say(finalText))
	r.LLM.Err = func(ctx context.Context) error { same.Store(llm.RouteOf(ctx) == llm.RouteOf(lead)); return nil }
	_, _ = r.Inv.Investigate(lead, "th/sub-1", "q", conv())
	if !same.Load() {
		t.Error("an enclosing route must be inherited, not replaced")
	}
}

func TestTimeContextEveryTurnAndFollowUp(t *testing.T) {
	r := newRig(t, say(finalText), say(finalText))
	ctx := context.Background()
	_, _ = r.Inv.Investigate(ctx, "th", "first", conv())
	_ = r.Mem.MarkRcaSent(ctx, "th")
	_, _ = r.Inv.Investigate(ctx, "th", "second", conv())
	h, _ := r.Mem.Get(ctx, "th")
	var turns []string
	for _, m := range h {
		if m.Role == "user" && m.Content.Blocks == nil {
			turns = append(turns, m.Content.Text)
		}
	}
	if len(turns) != 2 {
		t.Fatalf("turns %q", turns)
	}
	for _, m := range turns {
		if !strings.HasPrefix(m, "[TIME CONTEXT") {
			t.Errorf("turn lacks the time context: %q", m)
		}
	}
	if strings.Contains(turns[0], "[FOLLOW-UP") || !strings.Contains(turns[1], "[FOLLOW-UP — conversation mode") {
		t.Errorf("follow-up tag: %q / %q", turns[0], turns[1])
	}
}

func TestStaleEvidenceIsNamedOnTheNextTurn(t *testing.T) {
	r := newRig(t, say(finalText))
	ctx := context.Background()
	old := time.UnixMilli(r.Now.Load()).Add(-40 * time.Minute)
	_ = r.Mem.Append(ctx, "th", wire.Message{Role: "user", Content: wire.Content{Text: "what is broken?"}})
	_ = r.Mem.Append(ctx, "th", wire.Message{Role: "assistant", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "tool_use", ID: "1", Name: "k8s_cluster_health", Input: map[string]any{}}}}})
	_ = r.Mem.Append(ctx, "th", wire.Message{Role: "user", Content: wire.Content{Blocks: []wire.ContentBlock{
		{Type: "tool_result", ToolUseID: "1", Content: "59 pods"}, {Type: "text", Text: EvidenceStamp(old)}}}})
	_ = r.Mem.Append(ctx, "th", wire.Message{Role: "assistant", Content: wire.Content{Text: "all fine"}})
	hist, _ := r.Mem.Get(ctx, "th")
	notice := StaleEvidenceNotice(hist, time.UnixMilli(r.Now.Load()))
	if notice == "" {
		t.Fatal("fixture should be stale")
	}
	_, _ = r.Inv.Investigate(ctx, "th", "and now?", conv())
	h, _ := r.Mem.Get(ctx, "th")
	if got := h[len(h)-2].Content.Text; !strings.Contains(got, notice) {
		t.Errorf("the turn lacks the staleness line %q: %q", notice, got)
	}
}

func skillNames(t *testing.T, r *rig, thread string) []string {
	t.Helper()
	n, err := r.Mem.GetSkills(context.Background(), thread)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// KubernetesPodNotHealthy fires for an OOMKill, a failed probe and an unpullable image alike; the
// events name the failure, so the playbook has to come from the tool evidence.
func TestEvidenceSelectsThePlaybookTheAlertTextDoesNot(t *testing.T) {
	r := newRig(t, use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "a"})), say(finalText))
	r.MCP.Do = func(context.Context, string, map[string]any) (string, error) {
		return "Warning Failed kubelet Failed to pull image \"ghcr.io/acme/web:v9\": manifest unknown\nWarning Failed kubelet Error: ImagePullBackOff", nil
	}
	alert := "KubernetesPodNotHealthy\n*Summary:* Pod has been in a non-ready state for longer than 15 minutes"
	_, err := r.Inv.Investigate(context.Background(), "th", alert, InvestigateOptions{Mode: ModeAlert, Trigger: alert, MaxIterations: intp(6)})
	if err != nil {
		t.Fatal(err)
	}
	if n := skillNames(t, r, "th"); !slices.Contains(n, "imagepullbackoff") || !slices.Contains(n, "rca-format") {
		t.Errorf("stored playbooks %v", n)
	}
	// the second request carries the playbook the first one lacked, in the first user message
	first := func(req []wire.Message) string { return req[0].Content.Text }
	if strings.Contains(first(r.LLM.Reqs[0]), "--- skill: imagepullbackoff ---") || !strings.Contains(first(r.LLM.Reqs[1]), "--- skill: imagepullbackoff ---") {
		t.Error("the playbook must ride the first user message from the round after the evidence")
	}
}

func TestThreadPlaybooksRehydrateAndDecay(t *testing.T) {
	r := newRig(t, say(finalText))
	ctx := context.Background()
	_ = r.Mem.SetSkills(ctx, "th", []string{"oomkilled", "imagepullbackoff", "high-latency", "pod-terminating", "gitops-drift"})
	if _, err := r.Inv.Investigate(ctx, "th", "berapa pod yang jalan?", conv()); err != nil {
		t.Fatal(err)
	}
	// restored from memory, then aged to the two newest; a conversation turn gets no mode skill back
	got := skillNames(t, r, "th")
	want := []string{"pod-terminating", "gitops-drift"}
	if !slices.Equal(got, want) {
		t.Errorf("playbooks after the turn = %v, want %v", got, want)
	}
	if !strings.Contains(fmt.Sprint(r.LLM.Reqs[0][0].Content.Text), "--- skill: gitops-drift ---") {
		t.Error("the carried playbook must reach the model")
	}
	// a skill deleted from the registry does not come back
	_ = r.Mem.SetSkills(ctx, "th2", []string{"no-such-skill", "oomkilled"})
	r2 := newRig(t, say(finalText))
	r2.Mem = r.Mem
	d := r2.Inv.d
	d.Memory = r.Mem
	inv, _ := New(d)
	r.LLM.steps, r.LLM.n = []stepFn{say(finalText)}, 0
	_, _ = inv.Investigate(ctx, "th2", "q", conv())
	if n := inv.threads.Names("th2"); slices.Contains(n, "no-such-skill") {
		t.Errorf("dangling name resurrected: %v", n)
	}
}

func TestProgressIsReportedPerRoundAndCannotBreakARun(t *testing.T) {
	r := newRig(t, use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "a"}), toolUse("b", "k8s_list_pods", map[string]any{"namespace": "a", "x": 1.0})),
		use(toolUse("c", "prometheus_query", map[string]any{"q": "up"})), say(finalText))
	var reports []string
	o := InvestigateOptions{Mode: ModeAlert, OnProgress: func(round int, tools []string) {
		reports = append(reports, fmt.Sprint(round, tools))
		panic("slack is down")
	}}
	got, err := r.Inv.Investigate(context.Background(), "th", "alert", o)
	if err != nil || got != finalText {
		t.Fatalf("got %q err %v", got, err)
	}
	if !slices.Equal(reports, []string{"1 [k8s_list_pods]", "2 [prometheus_query]"}) {
		t.Errorf("reports %v", reports)
	}
}

func TestMemoServesARepeatAndCollapsesAParallelPair(t *testing.T) {
	var served atomic.Int32
	same := map[string]any{"namespace": "a"}
	r := newRig(t,
		use(toolUse("a", "k8s_list_pods", same), toolUse("b", "k8s_list_pods", same)),
		use(toolUse("c", "k8s_list_pods", same)), say(finalText))
	r.MCP.Do = func(context.Context, string, map[string]any) (string, error) {
		served.Add(1)
		time.Sleep(20 * time.Millisecond) // long enough for the twin to find the in-flight entry
		return `{"pods":3}`, nil
	}
	if _, err := r.Inv.Investigate(context.Background(), "th", "q", InvestigateOptions{Mode: ModeAlert}); err != nil {
		t.Fatal(err)
	}
	if n := served.Load(); n != 1 {
		t.Errorf("the server saw %d calls, want 1", n)
	}
	h, _ := r.Mem.Get(context.Background(), "th")
	var repeats int
	for _, m := range h {
		for _, b := range m.Content.Blocks {
			if b.Type == "tool_result" && strings.HasPrefix(b.Content, RepeatNotice) {
				repeats++
			}
		}
	}
	if repeats != 2 {
		t.Errorf("%d results carried the repeat notice, want 2 (the parallel twin and the next round)", repeats)
	}
	if !slices.Contains(r.Sink.gates(), "repeat-call:memo") {
		t.Errorf("gates %v", r.Sink.gates())
	}
}

func TestMemoDoesNotPinAFailureAndHonoursTheWindow(t *testing.T) {
	var n atomic.Int32
	r := newRig(t,
		use(toolUse("a", "k8s_get_pod_logs", map[string]any{"pod_name": "p", "tail_lines": 50.0})),
		use(toolUse("b", "k8s_get_pod_logs", map[string]any{"pod_name": "p", "tail_lines": 50.0})),  // retry after the failure: runs
		use(toolUse("c", "k8s_get_pod_logs", map[string]any{"pod_name": "p", "tail_lines": 10.0})),  // narrower: from the memo
		use(toolUse("d", "k8s_get_pod_logs", map[string]any{"pod_name": "p", "tail_lines": 200.0})), // wider: runs
		say(finalText))
	r.MCP.Do = func(context.Context, string, map[string]any) (string, error) {
		if n.Add(1) == 1 {
			return "", fmt.Errorf("transient")
		}
		return "line", nil
	}
	if _, err := r.Inv.Investigate(context.Background(), "th", "q", InvestigateOptions{Mode: ModeAlert, MaxIterations: intp(8)}); err != nil {
		t.Fatal(err)
	}
	if got := n.Load(); got != 3 {
		t.Errorf("server calls = %d, want 3 (failed, retry, wider)", got)
	}
}

func TestMemoWaitDoesNotHangOnACancelledRun(t *testing.T) {
	e := newMemoEntry(nil) // never settles
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { _, err := e.wait(ctx); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("want ctx error")
		}
	case <-time.After(time.Second):
		t.Fatal("wait hung")
	}
}

func TestMemoTableEvictsAndSnapshotsSettledOnly(t *testing.T) {
	m := newMemoTable()
	m.reset("a")
	k1, _ := m.claim("a", "k1", nil)
	k1.settle("x", nil)
	m.claim("a", "k2", nil) // in flight
	got := m.Settled("a")
	if len(got) != 1 {
		t.Fatalf("settled = %v", got)
	}
	if txt, _ := got["k1"].Result(); txt != "x" {
		t.Errorf("k1 = %q", txt)
	}
	m.drop("a")
	if e, owner := m.claim("a", "k3", nil); !owner || e == nil {
		t.Error("an evicted thread still gets an entry to run against")
	}
	if len(m.Settled("a")) != 0 {
		t.Error("dropped thread kept entries")
	}
}

type fakeDelegates struct {
	got  []wire.ContentBlock
	saw  bool
	used atomic.Bool
}

func (f *fakeDelegates) Offer(tools []wire.ToolDefinition, depth, maxRounds int) []wire.ToolDefinition {
	if depth == 0 && maxRounds == NoToolBudget {
		return append(tools, def(DelegateTool, "delegate"))
	}
	return tools
}

func (f *fakeDelegates) Run(_ context.Context, _ *RunCtx, calls []wire.ContentBlock) ([]wire.ContentBlock, bool) {
	f.used.Store(true)
	f.got = calls
	out := make([]wire.ContentBlock, len(calls))
	for n, c := range calls {
		out[n] = toolResult(c.ID, "[delegate: h]\nCONTRADICTED")
	}
	return out, f.saw
}

func TestDelegationSeam(t *testing.T) {
	r := newRig(t, use(toolUse("a", DelegateTool, map[string]any{"hypothesis": "h"}), toolUse("b", "k8s_list_pods", nil)), say(finalText))
	f := &fakeDelegates{saw: true}
	r.Inv.SetDelegates(f)
	if _, err := r.Inv.Investigate(context.Background(), "th", "alert", InvestigateOptions{Mode: ModeAlert}); err != nil {
		t.Fatal(err)
	}
	if !f.used.Load() || len(f.got) != 1 || f.got[0].ID != "a" {
		t.Fatalf("delegate got %+v", f.got)
	}
	if !slices.ContainsFunc(r.LLM.Tools[0], func(d wire.ToolDefinition) bool { return d.Name == DelegateTool }) {
		t.Error("the delegate tool is offered to an unlimited lead run")
	}
	if calls := r.MCP.calls(); len(calls) != 1 || !strings.HasPrefix(calls[0], "k8s_list_pods") {
		t.Errorf("the delegate call must not reach the MCP server: %v", calls)
	}
	r.assertAllPaired(t, "th")
}

func TestUsageIsRecordedOncePerRoundWithoutBlocking(t *testing.T) {
	r := newRig(t, reply(llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: finalText}}, StopReason: "end_turn",
		Usage: &wire.TokenUsage{InputTokens: 10, OutputTokens: 5}}, Backend: "b", Route: "light", Model: "m"}))
	d := r.Inv.d
	d.Usage = usage.New(nil)
	inv, _ := New(d)
	got, err := inv.Investigate(context.Background(), "th", "q", conv())
	if err != nil || got != finalText {
		t.Fatalf("got %q err %v", got, err)
	}
}

// byThread answers each thread from its own script, so parallel runs over one Investigator stay
// deterministic.
type byThread struct {
	mu      sync.Mutex
	scripts map[string]*scriptLLM
}

func (b *byThread) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (llm.Response, error) {
	b.mu.Lock()
	s := b.scripts[logger.CorrelationID(ctx)]
	b.mu.Unlock()
	return s.Chat(ctx, msgs, tools, system)
}

// The memo, the thread skills and the recorder are shared by every run of an Investigator, and
// delegates run in parallel under one process. Run under -race (CI does).
func TestParallelRunsShareNothingTheyShouldNot(t *testing.T) {
	r := newRig(t)
	per := &byThread{scripts: map[string]*scriptLLM{}}
	for n := range 8 {
		th := fmt.Sprintf("th-%d", n)
		ns := map[string]any{"namespace": th}
		per.scripts[th] = &scriptLLM{steps: []stepFn{use(toolUse("a", "k8s_list_pods", ns), toolUse("b", "k8s_list_pods", ns)), say(finalText + th)}}
	}
	d := r.Inv.d
	d.LLM = per
	inv, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for n := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			th := fmt.Sprintf("th-%d", n)
			got, err := inv.Investigate(context.Background(), th, "q", InvestigateOptions{Mode: ModeAlert})
			if err != nil || got != finalText+th {
				t.Errorf("%s: got %q err %v", th, got, err)
			}
		}()
	}
	wg.Wait()
	if n := len(r.MCP.calls()); n != 8 {
		t.Errorf("each thread runs its twin pair once: %d server calls, want 8", n)
	}
}
