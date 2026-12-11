package vm

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/llm"
)

// fakeInner is the wrapped MCP backend: it answers the balance's reads from the case and records calls.
type fakeInner struct {
	mu    sync.Mutex
	calls []string
	reply func(name string, args map[string]any) string
}

func (f *fakeInner) Connect(context.Context) error { return nil }
func (f *fakeInner) Close() error                  { return nil }
func (f *fakeInner) Ping(context.Context) error    { return nil }
func (f *fakeInner) ListTools(context.Context) ([]llm.ToolDefinition, error) {
	return []llm.ToolDefinition{{Name: "k8s_list_pods", Description: "list", InputSchema: json.RawMessage(`{}`)}}, nil
}
func (f *fakeInner) CallTool(_ context.Context, name string, args map[string]any) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
	if f.reply == nil {
		return "inner", nil
	}
	return f.reply(name, args), nil
}

type fakeResult struct {
	Status string
	Result map[string]any
}

// fakeStore serves one golden case and records every write the tools make.
type fakeStore struct {
	reg                              *struct{ Units []string }
	cands                            []SnapshotCandidate
	hosts                            []VMHostRow
	history                          []StoredPoint
	readID                           *int64
	results                          []*fakeResult
	queued, readQueued, historyAsked []any
	asked                            []string
	expired                          []any
}

func (s *fakeStore) Registered(context.Context, string) ([]string, bool, error) {
	if s.reg == nil {
		return nil, false, nil
	}
	return s.reg.Units, true, nil
}
func (s *fakeStore) Enqueue(_ context.Context, host, unit string, rid *int64) (int64, bool, error) {
	var r any
	if rid != nil {
		r = *rid
	}
	s.queued = append(s.queued, []any{host, unit, r})
	return 41, true, nil
}
func (s *fakeStore) SnapshotCandidates(_ context.Context, node string) ([]SnapshotCandidate, error) {
	s.asked = append(s.asked, node)
	return s.cands, nil
}
func (s *fakeStore) History(_ context.Context, host string, hours int) ([]StoredPoint, error) {
	s.historyAsked = append(s.historyAsked, []any{host, hours})
	return s.history, nil
}
func (s *fakeStore) Hosts(context.Context) ([]VMHostRow, error) { return s.hosts, nil }
func (s *fakeStore) EnqueueRead(_ context.Context, host, unit string, p ReadParams) (int64, bool, error) {
	params := map[string]any{"lines": p.Lines}
	if p.SinceMinutes > 0 {
		params["sinceMinutes"] = p.SinceMinutes
	}
	s.readQueued = append(s.readQueued, []any{host, unit, params})
	if s.readID == nil {
		return 0, false, nil
	}
	return *s.readID, true, nil
}
func (s *fakeStore) ActionResult(context.Context, int64) (string, map[string]any, bool, error) {
	if len(s.results) == 0 {
		return "pending", nil, true, nil
	}
	r := s.results[0]
	s.results = s.results[1:]
	if r == nil {
		return "", nil, false, nil
	}
	return r.Status, r.Result, true, nil
}
func (s *fakeStore) ExpireAction(_ context.Context, id int64) error {
	s.expired = append(s.expired, id)
	return nil
}

type toolCase struct {
	Name    string
	Tool    string
	Input   map[string]any
	Scope   struct{ Cluster, Local *string }
	Reg     *struct{ Units []string }
	Cands   []SnapshotCandidate
	Hosts   []VMHostRow
	History []StoredPoint
	ReadEnq *int64
	Results []*fakeResult
	Inner   *struct {
		Leases                map[string]string
		Watches, RSS, Kubelet *string
	}
	Want struct {
		Out string
		Eff map[string]any
	}
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func innerFor(c *toolCase) *fakeInner {
	f := &fakeInner{}
	if c.Inner == nil {
		return f
	}
	val := func(p *string) string {
		if p == nil {
			return "Error: no data"
		}
		return *p
	}
	f.reply = func(name string, args map[string]any) string {
		if name == "k8s_get_resource" {
			if l, ok := c.Inner.Leases[args["name"].(string)]; ok {
				return l
			}
			return "Error: no lease"
		}
		q := args["query"].(string)
		switch {
		case strings.Contains(q, "longrunning"):
			return val(c.Inner.Watches)
		case strings.Contains(q, "resident"):
			return val(c.Inner.RSS)
		case strings.Contains(q, "kubelet"):
			return val(c.Inner.Kubelet)
		}
		return "Error: no data"
	}
	return f
}

func nz(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

func anyOf(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func sortedStrings(v any) any {
	xs, _ := v.([]any)
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i], _ = x.(string)
	}
	sort.Strings(out)
	return out
}

func TestVMToolsMatchTS(t *testing.T) {
	var cases []toolCase
	readGolden(t, "vmtools", &cases)
	wantCount(t, len(cases), 85)
	perTool := map[string]int{}
	for _, c := range cases {
		perTool[c.Tool]++
		s := &fakeStore{reg: c.Reg, cands: c.Cands, hosts: c.Hosts, history: c.History, readID: c.ReadEnq, results: c.Results}
		inner, sleeps := innerFor(&c), 0
		tools := WithTools(inner, s, ToolOptions{
			Scope: func(context.Context) (string, string) { return str(c.Scope.Cluster), str(c.Scope.Local) },
			Sleep: func(context.Context, time.Duration) error { sleeps++; return nil },
		})
		out, err := tools.CallTool(context.Background(), c.Tool, c.Input)
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if out != c.Want.Out {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, out, c.Want.Out)
		}
		got := map[string]any{
			"queued": nz(s.queued), "asked": nz(anyStrings(s.asked)), "historyAsked": nz(s.historyAsked),
			"readQueued": nz(s.readQueued), "expired": nz(s.expired), "sleeps": sleeps,
			"innerCalls": sortedStrings(anyOf(t, anyStrings(inner.calls))),
		}
		want := map[string]any{}
		for k, v := range c.Want.Eff {
			want[k] = v
		}
		want["innerCalls"] = sortedStrings(want["innerCalls"])
		if !reflect.DeepEqual(anyOf(t, got), anyOf(t, want)) {
			t.Errorf("%s effects:\n got %v\nwant %v", c.Name, anyOf(t, got), anyOf(t, want))
		}
	}
	for tool, n := range map[string]int{RestartTool: 11, "k8s_list_pods": 1, SnapshotTool: 19, HistoryTool: 12, JournalTool: 32, BalanceTool: 10} {
		if perTool[tool] != n {
			t.Errorf("%s: %d cases, want %d", tool, perTool[tool], n)
		}
	}
}

func anyStrings(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

func TestVMToolDefinitionsMatchTS(t *testing.T) {
	var defs []struct{ Name, Description, InputSchema string }
	readGolden(t, "vmtools_defs", &defs)
	wantCount(t, len(defs), 6)
	got, err := WithTools(&fakeInner{}, &fakeStore{}, ToolOptions{}).ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantCount(t, len(got), 6)
	for i, d := range defs {
		g := got[i]
		if g.Name != d.Name || g.Description != d.Description || string(g.InputSchema) != d.InputSchema {
			t.Errorf("tool %d %s differs from TS:\n got %s | %s | %s\nwant %s | %s | %s", i, d.Name, g.Name, g.Description, g.InputSchema, d.Name, d.Description, d.InputSchema)
		}
		if write := strings.HasPrefix(g.Description, "[WRITE]"); write != (g.Name == RestartTool) {
			t.Errorf("%s: [WRITE] prefix = %v", g.Name, write)
		}
	}
}

func TestJournalWaitStopsWithTheContext(t *testing.T) {
	id := int64(9)
	s := &fakeStore{reg: &struct{ Units []string }{}, cands: []SnapshotCandidate{{Name: "m1"}}, readID: &id}
	ctx, cancel := context.WithCancel(context.Background())
	tools := WithTools(&fakeInner{}, s, ToolOptions{Sleep: func(context.Context, time.Duration) error { cancel(); return ctx.Err() }})
	if _, err := tools.CallTool(ctx, JournalTool, map[string]any{"node": "m1", "unit": "kubelet"}); err == nil {
		t.Error("a cancelled turn is an error, not a timeout line")
	}
	if len(s.expired) != 1 {
		t.Error("a cut turn retires its read: nobody will read the answer")
	}
}
