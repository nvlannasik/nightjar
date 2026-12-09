package loop

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/prompts"
)

// stepFn is one scripted LLM turn; it sees the request it answers.
type stepFn func(req []wire.Message, tools []wire.ToolDefinition) llm.Response

type scriptLLM struct {
	mu    sync.Mutex
	steps []stepFn
	n     int
	Reqs  [][]wire.Message
	Tools [][]wire.ToolDefinition
	Err   func(ctx context.Context) error // consulted before each call
}

func (s *scriptLLM) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, _ string) (llm.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		if err := s.Err(ctx); err != nil {
			return llm.Response{}, err
		}
	}
	s.Reqs = append(s.Reqs, append([]wire.Message(nil), msgs...))
	s.Tools = append(s.Tools, tools)
	if s.n >= len(s.steps) {
		return llm.Response{}, context.DeadlineExceeded
	}
	f := s.steps[s.n]
	s.n++
	return f(msgs, tools), nil
}

func reply(r llm.Response) stepFn {
	return func([]wire.Message, []wire.ToolDefinition) llm.Response { return r }
}

func say(text string) stepFn {
	return reply(llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: text}}, StopReason: "end_turn"}})
}

func use(calls ...wire.ContentBlock) stepFn {
	return reply(llm.Response{Response: wire.Response{Content: calls, StopReason: "tool_use"}})
}

func toolUse(id, name string, in map[string]any) wire.ContentBlock {
	return wire.ContentBlock{Type: "tool_use", ID: id, Name: name, Input: in}
}

type fakeMCP struct {
	mu    sync.Mutex
	defs  []wire.ToolDefinition
	Calls []string // ToolCallKey of every call that reached the server, in start order
	Do    func(ctx context.Context, name string, args map[string]any) (string, error)
}

func (f *fakeMCP) Connect(context.Context) error { return nil }
func (f *fakeMCP) Close() error                  { return nil }
func (f *fakeMCP) Ping(context.Context) error    { return nil }
func (f *fakeMCP) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	return f.defs, nil
}
func (f *fakeMCP) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	f.mu.Lock()
	f.Calls = append(f.Calls, ToolCallKey(name, args))
	do := f.Do
	f.mu.Unlock()
	if do == nil {
		return `{"ok":true}`, nil
	}
	return do(ctx, name, args)
}

func (f *fakeMCP) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Calls...)
}

func def(name, desc string) wire.ToolDefinition {
	return wire.ToolDefinition{Name: name, Description: desc, InputSchema: json.RawMessage(`{"type":"object"}`)}
}

type memSink struct {
	mu   sync.Mutex
	rows []trace.Row
}

func (m *memSink) Insert(_ context.Context, rows []trace.Row) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, rows...)
	return nil
}

func (m *memSink) gates() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, r := range m.rows {
		if r.Kind == "gate" {
			out = append(out, *r.Name+":"+*r.Outcome)
		}
	}
	return out
}

func (m *memSink) count(kind string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.rows {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

// rig is one Investigator over scripted clients.
type rig struct {
	Inv  *Investigator
	LLM  *scriptLLM
	MCP  *fakeMCP
	Mem  *memory.Conversation
	Sink *memSink
	Now  *atomic.Int64 // unix ms
	Reg  *skills.Registry
}

func newRig(t *testing.T, steps ...stepFn) *rig {
	t.Helper()
	reg, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{LLM: &scriptLLM{steps: steps}, MCP: &fakeMCP{defs: []wire.ToolDefinition{
		def("k8s_get_pod_logs", "logs"), def("k8s_list_pods", "pods"), def("prometheus_query", "promql"),
		def("k8s_scale", "[WRITE] scale"),
	}}, Mem: memory.New(nil), Sink: &memSink{}, Now: &atomic.Int64{}, Reg: reg}
	r.Now.Store(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).UnixMilli())
	cfg := config.Config{InvestigationTimeout: 300 * time.Second}
	inv, err := New(Deps{LLM: r.LLM, MCP: r.MCP, Memory: r.Mem, Skills: reg, Recorder: trace.New(r.Sink, "test", "sha"),
		Budget: budget.Budget{ContextTokens: 200_000, ReserveTokens: 8_000, Smallest: "t", Loudest: "t"}, Config: cfg,
		Clusters: cluster.Registry{}, Now: func() time.Time { return time.UnixMilli(r.Now.Load()) }})
	if err != nil {
		t.Fatal(err)
	}
	r.Inv = inv
	return r
}

func (r *rig) advance(d time.Duration) { r.Now.Add(d.Milliseconds()) }

// assertPaired fails on any assistant tool_use not answered, id for id, by tool_result blocks that
// lead the very next user message — the invariant whose breach is a 400 from Anthropic.
func assertPaired(t *testing.T, where string, msgs []wire.Message) {
	t.Helper()
	for n, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		var ids []string
		for _, b := range m.Content.Blocks {
			if b.Type == "tool_use" {
				ids = append(ids, b.ID)
			}
		}
		if len(ids) == 0 {
			continue
		}
		if n+1 >= len(msgs) {
			t.Errorf("%s: message %d has tool_use %v and nothing after it", where, n, ids)
			continue
		}
		next := msgs[n+1]
		got := map[string]bool{}
		leading := true
		for _, b := range next.Content.Blocks {
			if b.Type == "tool_result" {
				if !leading {
					t.Errorf("%s: tool_result after a non-tool_result block in message %d", where, n+1)
				}
				got[b.ToolUseID] = true
			} else {
				leading = false
			}
		}
		for _, id := range ids {
			if !got[id] {
				t.Errorf("%s: tool_use %s (message %d) has no tool_result", where, id, n)
			}
		}
	}
}

func (r *rig) assertAllPaired(t *testing.T, thread string) {
	t.Helper()
	for n, req := range r.LLM.Reqs {
		// A request is the history up to the call: only a pair broken BEFORE the last message counts.
		assertPaired(t, "request "+string(rune('0'+n)), req)
	}
	h, _ := r.Mem.Get(context.Background(), thread)
	assertPaired(t, "stored history", h)
}
