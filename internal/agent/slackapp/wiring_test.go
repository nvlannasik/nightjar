package slackapp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/prompts"
)

// The multi-cluster wiring cases of TS cluster/wiring.test.ts, driven through the REAL mention path
// over the REAL loop.Investigator, a scripted model and an MCP that records the cluster each call
// carried.

var multi = cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}

type scriptLLM struct {
	mu    sync.Mutex
	steps []llm.Response
	n     int
	reqs  [][]wire.Message
}

func (s *scriptLLM) Chat(_ context.Context, msgs []wire.Message, _ []wire.ToolDefinition, _ string) (llm.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, append([]wire.Message(nil), msgs...))
	i := min(s.n, len(s.steps)-1)
	s.n++
	return s.steps[i], nil
}

func (s *scriptLLM) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

func (s *scriptLLM) request(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.reqs[i])
	return string(b)
}

type clusterMCP struct {
	mu   sync.Mutex
	seen []string // "<tool>@<cluster or ->" per call
}

func (m *clusterMCP) Connect(context.Context) error { return nil }
func (m *clusterMCP) Close() error                  { return nil }
func (m *clusterMCP) Ping(context.Context) error    { return nil }
func (m *clusterMCP) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	return []wire.ToolDefinition{{Name: "k8s_list_pods", Description: "pods", InputSchema: []byte(`{"type":"object"}`)}}, nil
}

func (m *clusterMCP) CallTool(c context.Context, name string, _ map[string]any) (string, error) {
	cl, bound, _ := cluster.Current(c)
	if !bound {
		cl = "-"
	}
	m.mu.Lock()
	m.seen = append(m.seen, name+"@"+cl)
	m.mu.Unlock()
	return `{"items":[{"name":"web-1"}]}`, nil
}

func (m *clusterMCP) calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.seen...)
}

// realRig is the app over the real investigator: the model reads one pod list per question, then answers.
func realRig(t *testing.T, mut ...func(*Deps)) (*rig, *scriptLLM, *clusterMCP) {
	t.Helper()
	sk, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	tool := llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "tool_use", ID: "t1", Name: "k8s_list_pods", Input: map[string]any{}}}, StopReason: "tool_use"}}
	say := llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: "All pods look fine."}}, StopReason: "end_turn"}}
	model := &scriptLLM{steps: []llm.Response{tool, say}}
	mcp := &clusterMCP{}
	g := newRig(t, append([]func(*Deps){func(d *Deps) { d.Reg = multi }}, mut...)...)
	inv, err := loop.New(loop.Deps{LLM: model, MCP: mcp, Memory: g.mem, Skills: sk, Recorder: trace.New(nil, "test", "sha"),
		Budget: budget.Budget{ContextTokens: 200_000, ReserveTokens: 8_000, Smallest: "t", Loudest: "t"},
		Config: config.Config{InvestigationTimeout: 300 * time.Second}, Clusters: multi})
	if err != nil {
		t.Fatal(err)
	}
	g.app.Inv = inv
	return g, model, mcp
}

// reply is the model's script again: one pod read, then the answer.
func (s *scriptLLM) rewind() {
	s.mu.Lock()
	s.n = 0
	s.mu.Unlock()
}

func TestAMentionBindsTheThreadAndAFollowUpKeepsIt(t *testing.T) {
	g, model, mcp := realRig(t)
	g.mention("U1", "di stg pod mana yang restart?", "")
	if got := mcp.calls(); len(got) != 1 || got[0] != "k8s_list_pods@stg" {
		t.Fatalf("calls %v", got)
	}
	if !strings.Contains(model.request(0), "[Cluster: stg]") {
		t.Error("the model was not told its cluster")
	}
	model.rewind()
	g.mention("U1", "pod yang lain bagaimana?", "100.9")
	if got := mcp.calls(); len(got) != 2 || got[1] != "k8s_list_pods@stg" {
		t.Fatalf("a follow-up left the thread's cluster: %v", got)
	}
	if cl, _ := g.mem.GetCluster(ctx, "100.9"); cl != "stg" {
		t.Errorf("bound to %q", cl)
	}
}

func TestABoundThreadKeepsItsClusterUnlessTheMessageSwitches(t *testing.T) {
	g, model, mcp := realRig(t)
	g.mention("U1", "cek di stg", "")
	model.rewind()
	g.mention("U1", "di dev juga begitu?", "100.9") // names another cluster, does not switch: asked, never answered
	if cl, _ := g.mem.GetCluster(ctx, "100.9"); cl != "stg" {
		t.Fatalf("a mention that only names dev moved the thread to %q", cl)
	}
	before := model.calls()
	g.mention("U1", "pindah ke dev", "100.9")
	if cl, _ := g.mem.GetCluster(ctx, "100.9"); cl != "dev" {
		t.Fatalf("the thread is bound to %q after an explicit switch", cl)
	}
	if model.calls() == before {
		t.Error("the switching message was not answered")
	}
	if got := mcp.calls(); got[len(got)-1] != "k8s_list_pods@dev" {
		t.Errorf("calls %v", got)
	}
	if !contains(g.texts(), cluster.ReplySwitched("stg", "dev", true)) {
		t.Errorf("no switch line in %q", g.texts())
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// Review Focus 4. A mention in a thread bound to another cluster, or in an unbound thread, is asked or
// told how to switch, and is never answered about the wrong cluster: no model call, no tool call. The
// question it asked resumes against the cluster the user names, and only that one.
func TestMentionNeverAnswersAboutAnotherCluster(t *testing.T) {
	t.Run("a thread bound to A asked about B is told how to switch", func(t *testing.T) {
		g, model, mcp := realRig(t)
		g.mention("U1", "cek di stg", "")
		model.rewind()
		base, calls := model.calls(), len(mcp.calls())
		g.mention("U1", "unused resources on dev cluster", "100.9")
		if model.calls() != base || len(mcp.calls()) != calls {
			t.Fatalf("the model or a tool ran for a question about another cluster: %d LLM calls, tools %v", model.calls()-base, mcp.calls())
		}
		got := g.texts()
		if want := cluster.ReplyOther("stg", "dev", false); got[len(got)-1] != want || !strings.Contains(want, `"switch to dev"`) {
			t.Fatalf("last post %q, want the switch instructions %q", got[len(got)-1], want)
		}
	})
	t.Run("an unbound thread is asked which cluster, and the model is not called", func(t *testing.T) {
		g, model, mcp := realRig(t)
		g.mention("U1", "pod mana yang restart?", "")
		if model.calls() != 0 || len(mcp.calls()) != 0 {
			t.Fatalf("the model or a tool ran in an unbound thread: %d LLM calls, tools %v", model.calls(), mcp.calls())
		}
		got := g.texts()
		if want := cluster.ReplyWhich(multi.Names, true); got[len(got)-1] != want || !strings.Contains(want, "`dev`, `stg`") {
			t.Fatalf("last post %q, want %q", got[len(got)-1], want)
		}
	})
	t.Run("naming a cluster resumes the question against that cluster only", func(t *testing.T) {
		g, model, mcp := realRig(t)
		g.mention("U1", "pod mana yang restart?", "")
		g.mention("U1", "stg", "100.9")
		if model.calls() == 0 {
			t.Fatal("the resumed question was never answered")
		}
		for _, c := range mcp.calls() {
			if c != "k8s_list_pods@stg" {
				t.Errorf("a tool call carried %q: want stg only", c)
			}
		}
		if len(mcp.calls()) == 0 {
			t.Error("no tool ran")
		}
		if !strings.Contains(model.request(0), "pod mana yang restart") || !strings.Contains(model.request(0), "[Cluster: stg]") {
			t.Errorf("the model did not get the original question under stg: %s", model.request(0))
		}
	})
	t.Run("memory that cannot write still asks, never answers", func(t *testing.T) {
		var fm *failingMemory
		g, model, mcp := realRig(t, func(d *Deps) { fm = &failingMemory{Memory: d.Mem}; d.Mem = fm })
		g.mention("U1", "cek di stg", "") // binds while memory works
		model.rewind()
		base, calls := model.calls(), len(mcp.calls())
		fm.broken.Store(true)
		const switchText = "switch to dev, pod mana yang restart?"
		g.mention("U1", switchText, "100.9") // the switch cannot be stored: told how, not answered about stg or dev
		if got, want := g.texts(), cluster.ReplyOther("stg", "dev", cluster.SpeaksIndonesian(switchText)); got[len(got)-1] != want {
			t.Fatalf("last post %q, want %q", got[len(got)-1], want)
		}
		if model.calls() != base || len(mcp.calls()) != calls {
			t.Fatalf("a switch memory refused was answered: %d LLM calls, tools %v", model.calls()-base, mcp.calls()[calls:])
		}
		g.mention("U1", "pod mana yang restart?", "100.9") // still stg: answered about stg, its own cluster
		for _, c := range mcp.calls()[calls:] {
			if c != "k8s_list_pods@stg" {
				t.Errorf("a tool call carried %q: the thread is stg's", c)
			}
		}
		if model.calls() == base {
			t.Error("the question in the thread's own cluster was never answered")
		}
		g2, model2, mcp2 := realRig(t, func(d *Deps) { d.Mem = &failingMemory{Memory: d.Mem, always: true} })
		g2.mention("U1", "di stg pod mana yang restart?", "") // names stg, but the binding cannot be stored
		if model2.calls() != 0 || len(mcp2.calls()) != 0 {
			t.Fatalf("an unbound thread was answered: %d LLM calls, tools %v", model2.calls(), mcp2.calls())
		}
		if got := g2.texts(); got[len(got)-1] != cluster.ReplyWhich(multi.Names, true) {
			t.Fatalf("last post %q: the user is asked which cluster", got[len(got)-1])
		}
	})
}

// failingMemory is conversation memory whose writes fail (Valkey down mid-turn): SetCluster and Append.
type failingMemory struct {
	Memory
	always bool
	broken atomic.Bool
}

func (f *failingMemory) SetCluster(ctx context.Context, th, cl string) error {
	if f.always || f.broken.Load() {
		return errors.New("valkey: connection refused")
	}
	return f.Memory.SetCluster(ctx, th, cl)
}

func (f *failingMemory) Append(ctx context.Context, th string, m wire.Message) error {
	if f.always || f.broken.Load() {
		return errors.New("valkey: connection refused")
	}
	return f.Memory.Append(ctx, th, m)
}

func TestAMentionNamingARegisteredVMBindsItAndAClusterNameUnbindsIt(t *testing.T) {
	vms := fakeVMs{"vm1": {Host: "vm1", Units: []string{"nginx"}}, "vm10": {Host: "vm10"}}
	g := newRig(t, func(d *Deps) { d.Reg = multi; d.VMs = vms })
	g.mention("U1", "cek nginx di vm1", "")
	o := g.inv.calls()[0].Opts
	if o.VM == nil || o.VM.Host != "vm1" || len(g.texts()) != 2 {
		t.Fatalf("a VM mention: opts %+v, posts %q (no cluster question for a VM thread)", o, g.texts())
	}
	if vm, _ := g.mem.GetVm(ctx, "100.9"); vm != "vm1" {
		t.Errorf("bound to %q", vm)
	}
	g.mention("U1", "dan sekarang?", "100.9") // names nothing: keeps what the thread had
	if o := g.inv.calls()[1].Opts; o.VM == nil || o.VM.Host != "vm1" {
		t.Errorf("a follow-up lost the VM: %+v", o.VM)
	}
	g.mention("U1", "sekarang cek di stg", "100.9")
	if o := g.inv.calls()[2].Opts; o.VM != nil {
		t.Errorf("a cluster name must unbind the VM: %+v", o.VM)
	}
	if vm, _ := g.mem.GetVm(ctx, "100.9"); vm != "" {
		t.Errorf("still bound to %q", vm)
	}
	// Whole words only: vm1 is not named by vm10.
	if hostNamed("cek vm10", "vm1") || !hostNamed("cek VM1 ya", "vm1") || hostNamed("cek vm1.", "vm1") || hostNamed("my-vm1", "vm1") {
		t.Error("host matching is not whole-word")
	}
}

type fakeVMs map[string]loop.VMTarget

func (f fakeVMs) Hosts(context.Context) ([]loop.VMTarget, error) {
	var out []loop.VMTarget
	for _, v := range f {
		out = append(out, v)
	}
	return out, nil
}

func (f fakeVMs) Registered(_ context.Context, h string) (*loop.VMTarget, error) {
	if v, ok := f[h]; ok {
		return &v, nil
	}
	return nil, nil
}

// Each cluster has its own model: the cache the tour reads is keyed by cluster, so a tour in an stg
// thread can never read dev's model, nor the other way round.
func TestEachClusterHasItsOwnModel(t *testing.T) {
	var mu sync.Mutex
	var built []string
	cache := onboarding.NewClusterModelCache(func(_ context.Context, cl, ns string) *onboarding.ClusterModel {
		mu.Lock()
		built = append(built, cl+"/"+ns)
		mu.Unlock()
		return &onboarding.ClusterModel{}
	}, time.Hour, nil)
	g := newRig(t, func(d *Deps) {
		d.Reg = multi
		d.Tours = &Tours{Namespace: func(context.Context, string) string { return "sample-apps" },
			Model: func(c context.Context, cl, ns string) *onboarding.ClusterModel { return cache.Get(c, cl, ns) }}
	})
	for _, c := range []struct{ thread, text string }{{"A.1", "jelasin namespace sample-apps di stg"}, {"B.1", "jelasin namespace sample-apps di dev"}, {"A.1", "jelasin namespace sample-apps"}} {
		g.mention("U1", c.text, c.thread)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(built, ",") != "stg/sample-apps,dev/sample-apps" {
		t.Errorf("models built %v: one per cluster, a second stg tour within the TTL builds nothing", built)
	}
}
