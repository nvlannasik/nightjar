package replay

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// The proof the recording is complete (spec §9.1): run a real investigation against scripted clients
// with the recorder on, then replay what it recorded — same answer, same gates.

type scripted struct {
	mu    sync.Mutex
	steps []wire.Response
}

func (s *scripted) Chat(context.Context, []wire.Message, []wire.ToolDefinition, string) (llm.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.steps) == 0 {
		return llm.Response{}, errors.New("script exhausted")
	}
	r := s.steps[0]
	s.steps = s.steps[1:]
	return llm.Response{Response: r}, nil
}

const pod = "worker-6d9f8b7c5d-abcde"

type fakeCluster struct{}

func (fakeCluster) Connect(context.Context) error { return nil }
func (fakeCluster) Close() error                  { return nil }
func (fakeCluster) Ping(context.Context) error    { return nil }
func (fakeCluster) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	schema := json.RawMessage(`{"type":"object","properties":{}}`)
	return []wire.ToolDefinition{
		{Name: "k8s_list_pods", Description: "list pods", InputSchema: schema},
		{Name: "k8s_get_pod_logs", Description: "pod logs", InputSchema: schema},
		{Name: "k8s_rollout_restart", Description: "[WRITE] restart a workload", InputSchema: schema},
	}, nil
}
func (fakeCluster) CallTool(_ context.Context, name string, _ map[string]any) (string, error) {
	if name == "k8s_get_pod_logs" {
		return `{"logs":"` + strings.Repeat(`2026-10-01T03:01:16Z worker crashed: missing env DATABASE_URL\n`, 6) + `"}`, nil
	}
	return `[{"name":"` + pod + `","ready":true,"restarts":0,"status":"Running"}]`, nil
}

const (
	alert = "KubernetesPodCrashLooping: container worker in sample-apps is restarting in a loop (CrashLoopBackOff)"
	rca   = "*🔴 Severity:* `critical`\n\n*⚡ TL;DR*\n- worker crashloops on a missing env var\n\n" +
		"*🎯 Root Cause*\nworker exits at start: DATABASE_URL is not set\n\n" +
		"*🔧 Recommended Actions*\n1. *Immediate:* set DATABASE_URL on deployment `sample-apps/worker`\n\n" +
		"*📊 Confidence:* `Medium`"
)

func use(id, name string, in map[string]any) wire.Response {
	return wire.Response{Content: []wire.ContentBlock{{Type: "tool_use", ID: id, Name: name, Input: in}}, StopReason: "tool_use"}
}

func say(text string) wire.Response {
	return wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: text}}, StopReason: "end_turn"}
}

func lostRCA() []wire.Response {
	return []wire.Response{
		use("t1", "k8s_list_pods", map[string]any{"namespace": "sample-apps"}),
		say(rca),
		use("t2", "k8s_get_pod_logs", map[string]any{"namespace": "sample-apps", "pod_name": pod, "previous": true, "tail_lines": 200}),
		say("Here are the last 10 log lines from the affected pod, as requested: ..."),
	}
}

// record runs the scripted investigation with the app's wiring and returns what was recorded, as
// /api/trace would (the payload through JSON, as the store writes it).
func record(t *testing.T, cfg config.Config, script []wire.Response) (answer string, events []Event) {
	t.Helper()
	out := &sink{}
	rec := trace.New(out, "bench", "test")
	i, err := newInvestigator(cfg, &scripted{steps: script}, fakeCluster{}, rec, memory.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	answer, err = i.Investigate(context.Background(), "300.1", alert, loop.InvestigateOptions{Mode: loop.ModeAlert, Trigger: alert, Namespace: "sample-apps"})
	if err != nil {
		t.Fatal(err)
	}
	rec.Drain()
	out.mu.Lock()
	defer out.mu.Unlock()
	for _, r := range out.rows {
		e := Event{ThreadTs: r.ThreadTs, Seq: r.Seq, Kind: r.Kind, Name: r.Name, Outcome: r.Outcome}
		b, err := json.Marshal(r.Payload)
		if err == nil {
			err = json.Unmarshal(b, &e.Payload)
		}
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	return answer, events
}

func gatesOf(events []Event) []string {
	out := []string{}
	for _, e := range events {
		if e.Kind == "gate" {
			out = append(out, deref(e.Name)+":"+deref(e.Outcome))
		}
	}
	return out
}

func replayOf(t *testing.T, cfg config.Config, events []Event) Result {
	t.Helper()
	tr, err := SelectRun(events, "")
	if err != nil {
		t.Fatal(err)
	}
	return Replay(context.Background(), Case{Trace: tr}, cfg)
}

func TestRoundTripSameAnswerSameGates(t *testing.T) {
	cfg := hermeticConfig(t)
	answer, events := record(t, cfg, lostRCA())
	r := replayOf(t, cfg, events)
	if r.Outcome != OutcomeCompleted {
		t.Fatalf("%s: %s", r.Outcome, r.Where)
	}
	if r.Answer != answer {
		t.Errorf("answer\n got  %q\n want %q", r.Answer, answer)
	}
	if !slices.Equal(r.Gates, gatesOf(events)) {
		t.Errorf("gates %v, recorded %v", r.Gates, gatesOf(events))
	}
	if !slices.Contains(r.Gates, "nudge-lost-rca:kept") {
		t.Errorf("the fixture must exercise a nudge: %v", r.Gates)
	}
}

// A delegate's turns and tool calls replay from its own sub-thread, with the budgets and the
// delegation flag production recorded — not the local ones.
func TestRoundTripWithDelegate(t *testing.T) {
	local := hermeticConfig(t)
	prod := local
	prod.Subagents.Enabled, prod.Subagents.ToolRounds = true, 1
	answer, events := record(t, prod, []wire.Response{
		use("d0", "delegate_investigation", map[string]any{"hypothesis": "worker exits on a missing env var in namespace sample-apps"}),
		// the delegate: one log read, then its verdict
		use("s1", "k8s_get_pod_logs", map[string]any{"namespace": "sample-apps", "pod_name": pod, "tail_lines": 200}),
		say("SUPPORTED — the logs say DATABASE_URL is missing"),
		say(rca),
	})
	if !slices.ContainsFunc(events, func(e Event) bool { return e.ThreadTs == "300.1/sub-1" }) {
		t.Fatal("the fixture must record a delegate")
	}
	r := replayOf(t, local, events)
	if r.Outcome != OutcomeCompleted {
		t.Fatalf("%s: %s", r.Outcome, r.Where)
	}
	if r.Answer != answer || !slices.Equal(r.Gates, gatesOf(events)) {
		t.Errorf("answer %q gates %v\n recorded %q gates %v", r.Answer, r.Gates, answer, gatesOf(events))
	}
}

func TestReplayDivergesAndSaysWhere(t *testing.T) {
	cfg := hermeticConfig(t)
	_, events := record(t, cfg, lostRCA())
	last := -1
	for n, e := range events {
		if e.Kind == "llm" {
			last = n
		}
	}
	r := replayOf(t, cfg, slices.Delete(slices.Clone(events), last, last+1))
	if r.Outcome != OutcomeDiverged || !strings.Contains(r.Where, "LLM #4 on 300.1") {
		t.Errorf("%s: %q", r.Outcome, r.Where)
	}
	// and the other way: a recorded turn the run never asks for (it stopped early)
	r = replayOf(t, cfg, slices.Insert(slices.Clone(events), last+1, events[last]))
	if r.Outcome != OutcomeDiverged || !strings.Contains(r.Where, "recorded LLM #5 on 300.1 (investigate) never asked for") {
		t.Errorf("%s: %q", r.Outcome, r.Where)
	}
}

func TestReplayMCPServesInOrderLastRepeats(t *testing.T) {
	tool := func(result string) Event {
		e := ev(T, "a", "tool", map[string]any{"input": map[string]any{"namespace": "x"}, "result": result})
		e.Name = new("k8s_list_pods")
		return e
	}
	m, err := NewReplayMCP(Trace{Thread: T, Events: []Event{
		ev(T, "a", "start", map[string]any{"phase": "investigate", "tools": []any{}}), tool("first"), tool("second"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := logger.WithCorrelationID(context.Background(), T)
	var got []string
	for range 3 {
		s, _ := m.CallTool(ctx, "k8s_list_pods", map[string]any{"namespace": "x"})
		got = append(got, s)
	}
	if !slices.Equal(got, []string{"first", "second", "second"}) {
		t.Errorf("served %v", got)
	}
	if m.DivergedAt() != "" {
		t.Fatal("recorded calls must not diverge")
	}
	s, err := m.CallTool(ctx, "k8s_list_pods", map[string]any{"namespace": "other"})
	if err != nil || s != "Error: not recorded in this trace (k8s_list_pods)" || !strings.Contains(m.DivergedAt(), "k8s_list_pods") {
		t.Errorf("unrecorded: %q %v, divergedAt %q", s, err, m.DivergedAt())
	}
}

// The gate list is per thread in a fixed order whatever order the sub-runs' Finish landed in.
func TestSinkGatesAreLeadThenSubsInOrder(t *testing.T) {
	row := func(th, name string) trace.Row {
		n, o := name, "x"
		return trace.Row{ThreadTs: th, Kind: "gate", Name: &n, Outcome: &o}
	}
	s := &sink{}
	_ = s.Insert(context.Background(), []trace.Row{row("t/sub-2", "c"), row("t/sub-10", "d")})
	_ = s.Insert(context.Background(), []trace.Row{row("t/sub-1", "b1"), row("t/sub-1", "b2")})
	_ = s.Insert(context.Background(), []trace.Row{row("t", "a1"), row("t", "a2")})
	if got := s.gates(); !slices.Equal(got, []string{"a1:x", "a2:x", "b1:x", "b2:x", "c:x", "d:x"}) {
		t.Errorf("%v", got)
	}
}

func TestRoundTripWithDelegateGatesAreStable(t *testing.T) {
	local := hermeticConfig(t)
	prod := local
	prod.Subagents.Enabled, prod.Subagents.ToolRounds = true, 1
	_, events := record(t, prod, []wire.Response{
		use("d0", "delegate_investigation", map[string]any{"hypothesis": "worker exits on a missing env var in namespace sample-apps"}),
		use("s1", "k8s_get_pod_logs", map[string]any{"namespace": "sample-apps", "pod_name": pod, "tail_lines": 200}),
		say("SUPPORTED — the logs say DATABASE_URL is missing"),
		say(rca),
	})
	first := replayOf(t, local, events).Gates
	for range 50 {
		if got := replayOf(t, local, events).Gates; !slices.Equal(got, first) {
			t.Fatalf("gates changed between replays: %v vs %v", got, first)
		}
	}
}
