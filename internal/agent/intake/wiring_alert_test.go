package intake

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/prompts"
)

// The investigation-time wiring cases of TS cluster/wiring.test.ts: the REAL loop.Investigator under
// the Worker, over a scripted model and an MCP that records the cluster each call ran under.

type scriptedLLM struct {
	mu    sync.Mutex
	steps []llm.Response
	n     int
}

func (s *scriptedLLM) Chat(context.Context, []wire.Message, []wire.ToolDefinition, string) (llm.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := min(s.n, len(s.steps)-1) // the last step repeats: a gate that asks again gets the same answer
	s.n++
	return s.steps[i], nil
}

type clusterMCP struct {
	mu    sync.Mutex
	seen  []string // "<tool>@<cluster or ->" per call
	tools []wire.ToolDefinition
}

func (m *clusterMCP) Connect(context.Context) error { return nil }
func (m *clusterMCP) Close() error                  { return nil }
func (m *clusterMCP) Ping(context.Context) error    { return nil }
func (m *clusterMCP) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	return m.tools, nil
}
func (m *clusterMCP) CallTool(ctx context.Context, name string, _ map[string]any) (string, error) {
	cl, bound, _ := cluster.Current(ctx)
	if !bound {
		cl = "-"
	}
	m.mu.Lock()
	m.seen = append(m.seen, name+"@"+cl)
	m.mu.Unlock()
	return `{"items":[{"name":"checkout-gateway-774f8b79dd-lwhs4"}]}`, nil
}

func (m *clusterMCP) sawCluster(name, cl string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.seen {
		if s == name+"@"+cl {
			return true
		}
	}
	return false
}

var multi = cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}

// realRig is a Worker over the real investigator, whose model reads one pod list and then answers.
func realRig(t *testing.T, reg cluster.Registry, answer string, mut ...func(*WorkerDeps)) (*world, *rig, *clusterMCP) {
	t.Helper()
	sk, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	mcp := &clusterMCP{tools: []wire.ToolDefinition{{Name: "k8s_list_pods", Description: "pods", InputSchema: []byte(`{"type":"object"}`)}}}
	say := llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: answer}}, StopReason: "end_turn"}}
	tool := llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "tool_use", ID: "t1", Name: "k8s_list_pods", Input: map[string]any{}}}, StopReason: "tool_use"}}
	mem := memory.New(nil)
	inv, err := loop.New(loop.Deps{LLM: &scriptedLLM{steps: []llm.Response{tool, say}}, MCP: mcp, Memory: mem, Skills: sk, Recorder: trace.New(nil, "test", "sha"),
		Budget: budget.Budget{ContextTokens: 200_000, ReserveTokens: 8_000, Smallest: "t", Loudest: "t"}, Config: config.Config{InvestigationTimeout: 300 * time.Second},
		Clusters: reg, Now: func() time.Time { return NOW }})
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, withReg(reg))
	rg := newRig(w, append([]func(*WorkerDeps){func(d *WorkerDeps) { d.Runner, d.Memory = inv, mem }}, mut...)...)
	return w, rg, mcp
}

func realAnswer(t *testing.T) string { return answerOf(t, "alert-error-rate-proposal") } // Confidence: High

func jobFor(labels map[string]string) Job {
	return Job{Channel: "C-ALERTS", ThreadTs: "9.9", IssueText: "ALERT TEXT", Labels: labels, ChangeScope: changeScopeFor("sample-apps")}
}

// An alert with no cluster label in a multi-cluster setup investigates with no Kubernetes and its
// confidence is capped to Low, on the card and in the stored RCA.
func TestUnlabelledAlertIsCappedLow(t *testing.T) {
	w, rg, mcp := realRig(t, multi, realAnswer(t))
	rg.start(jobFor(map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps"}))
	if mcp.sawCluster("k8s_list_pods", "dev") || mcp.sawCluster("k8s_list_pods", "stg") {
		t.Errorf("an unlabelled alert read a cluster: %v", mcp.seen)
	}
	if len(rg.inc.stored) != 1 || !strings.Contains(rg.inc.stored[0].RCA, "Confidence:* `Low`") {
		t.Fatalf("stored RCA is not capped Low: %v", rg.inc.stored)
	}
	var card string
	for _, c := range w.poster.Calls() {
		if c.Blocks != "" {
			card = c.Blocks
		}
	}
	if !strings.Contains(card, "Confidence:* `Low`") || strings.Contains(card, "Confidence:* `High`") {
		t.Error("the card still shows the uncapped confidence")
	}
}

// A labelled alert binds its thread and the model's tool calls run under that cluster; High stays High.
func TestLabelledAlertReadsItsOwnClusterAndKeepsItsRating(t *testing.T) {
	_, rg, mcp := realRig(t, multi, realAnswer(t))
	rg.start(jobFor(map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps", "cluster": "stg"}))
	if !mcp.sawCluster("k8s_list_pods", "stg") {
		t.Errorf("the model's calls did not run under stg: %v", mcp.seen)
	}
	if len(rg.inc.stored) != 1 || strings.Contains(rg.inc.stored[0].RCA, "Confidence:* `Low`") {
		t.Error("a labelled alert was capped")
	}
	if got, _ := rg.wk.Memory.(*memory.Conversation).GetCluster(ctx, "9.9"); got != "stg" {
		t.Errorf("thread bound to %q, want stg", got)
	}
}

// An alert about a registered VM is a VM incident: no cluster, and not the unlabelled cap either.
func TestAlertAboutARegisteredVMIsAVMIncident(t *testing.T) {
	vm := func(_ context.Context, l map[string]string) *loop.VMTarget {
		if l["host"] == "vm1" {
			return &loop.VMTarget{Host: "vm1", Units: []string{"nginx"}}
		}
		return nil
	}
	_, rg, mcp := realRig(t, multi, realAnswer(t), func(d *WorkerDeps) { d.VMFor = vm })
	rg.start(jobFor(map[string]string{"alertname": "VmDown", "namespace": "sample-apps", "host": "vm1"}))
	if mcp.sawCluster("k8s_list_pods", "dev") {
		t.Error("a VM incident read a cluster")
	}
	if len(rg.inc.stored) != 1 || strings.Contains(rg.inc.stored[0].RCA, "Confidence:* `Low`") {
		t.Error("a VM incident was capped as unlabelled")
	}
}

// The change timeline is read per cluster: collectChanges binds the alert's own, since it runs before
// the investigation does.
func TestChangeTimelineIsReadUnderTheAlertsCluster(t *testing.T) {
	tools := &clusterMCP{}
	collect := func(c context.Context, labels map[string]string, at time.Time, subjects []string, thread string) (*changes.ChangeTimeline, error) {
		return changes.CollectChanges(c, changes.Deps{Tools: tools, Reg: multi, Now: func() time.Time { return NOW }}, labels, at, subjects, thread)
	}
	_, rg, _ := realRig(t, multi, realAnswer(t), func(d *WorkerDeps) { d.Collect = collect })
	rg.start(jobFor(map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps", "cluster": "stg"}))
	if !tools.sawCluster("k8s_change_timeline", "stg") {
		t.Errorf("the timeline was not read under stg: %v", tools.seen)
	}
	tools.seen = nil
	rg.start(Job{Channel: "C-ALERTS", ThreadTs: "9.8", IssueText: "x", Labels: map[string]string{"alertname": "A", "namespace": "sample-apps"}, ChangeScope: changeScopeFor("sample-apps")})
	if tools.sawCluster("k8s_change_timeline", "stg") || tools.sawCluster("k8s_change_timeline", "dev") {
		t.Errorf("an unlabelled alert's timeline read a cluster: %v", tools.seen)
	}
}

func changeScopeFor(string) alerts.ChangeScope {
	return alerts.ChangeScope{AlertAt: "2026-10-13T10:05:00.000Z", Subjects: []string{"checkout-gateway"}, ServiceSubjects: []string{"checkout-gateway"}}
}

type rowStore map[string]string

func (r rowStore) ThreadCluster(_ context.Context, ts string) (string, error) {
	if ts == "boom" {
		return "", errBoom
	}
	return r[ts], nil
}

// Past the conversation's TTL the incident row says which cluster a thread is about: the real
// Investigator's ThreadCluster reads it through the fallback.
func TestThreadClusterFallsBackToTheIncidentRow(t *testing.T) {
	sk, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	inv, err := loop.New(loop.Deps{LLM: &scriptedLLM{steps: []llm.Response{{}}}, MCP: &clusterMCP{}, Memory: memory.New(nil), Skills: sk, Recorder: trace.New(nil, "t", "s"),
		Budget: budget.Budget{ContextTokens: 200_000, ReserveTokens: 8_000, Smallest: "t", Loudest: "t"}, Config: config.Config{InvestigationTimeout: time.Minute},
		Clusters: multi, ThreadClusterFallback: ThreadClusterFallback(rowStore{"1.1": "stg"})})
	if err != nil {
		t.Fatal(err)
	}
	for ts, want := range map[string]string{"1.1": "stg", "2.2": "", "boom": ""} {
		if got := inv.ThreadCluster(ctx, ts); got != want {
			t.Errorf("thread %s: cluster %q, want %q", ts, got, want)
		}
	}
}

// The repeat step: a recurrence needs the same alertname AND the same subject inside the window; it
// is off at window 0; the run is capped to REPEAT_MAX_ITERATIONS and the new row is marked.
func TestRepeatStepMatchesOnSubjectAndHonoursTheWindow(t *testing.T) {
	prior := func(subjects []string) []incidents.RecentResolved {
		return []incidents.RecentResolved{{ID: 12, CreatedAt: at("2026-10-13T04:10:00Z"), ResolvedAt: at("2026-10-13T06:10:00Z"),
			RootCause: "OOM", GroupLabels: jobLabels, Subjects: subjects}}
	}
	cases := []struct {
		name     string
		subjects []string
		window   int
		wantCap  bool
	}{
		{"same subject", []string{"checkout-gateway"}, 24, true},
		{"another subject", []string{"orders-api"}, 24, false},
		{"window off", []string{"checkout-gateway"}, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newRig(newWorld(t), func(d *WorkerDeps) { d.Repeat.WindowHours = c.window })
			g.inc.resolved = prior(c.subjects)
			g.start(plainJob())
			capped := g.run.opts[0].MaxIterations != nil && *g.run.opts[0].MaxIterations == 3
			if capped != c.wantCap {
				t.Fatalf("capped = %v, want %v", capped, c.wantCap)
			}
			if has := strings.Contains(g.run.messages[0], "[RECURRENCE — this alert"); has != c.wantCap {
				t.Errorf("notice present = %v, want %v", has, c.wantCap)
			}
			if len(g.inc.repeats) != map[bool]int{true: 1, false: 0}[c.wantCap] {
				t.Errorf("repeat marks = %v", g.inc.repeats)
			}
			if c.window == 0 && len(g.inc.asked) != 0 {
				t.Error("the window is off but the store was asked")
			}
		})
	}
}
