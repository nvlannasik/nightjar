package remediation

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// scripted is a fake MCP: a tool answers its scripted text, or its error; an unscripted tool errors.
type scripted struct {
	mu    sync.Mutex
	out   map[string]string
	err   map[string]error
	names []string
	calls []string
	args  map[string]map[string]any
}

func (s *scripted) Connect(context.Context) error { return nil }
func (s *scripted) Close() error                  { return nil }
func (s *scripted) Ping(context.Context) error    { return nil }
func (s *scripted) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	var d []wire.ToolDefinition
	for _, n := range s.names {
		d = append(d, wire.ToolDefinition{Name: n})
	}
	return d, nil
}
func (s *scripted) CallTool(_ context.Context, name string, a map[string]any) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, name)
	if s.args == nil {
		s.args = map[string]map[string]any{}
	}
	s.args[name] = a
	if e := s.err[name]; e != nil {
		return "", e
	}
	if o, ok := s.out[name]; ok {
		return o, nil
	}
	return "", errors.New("unscripted " + name)
}

type noLLM struct{ llm.Client }
type noStore struct{ RemediationStore }
type noChecks struct{ CheckScheduler }

type fakeMem map[string][]wire.Message

func (m fakeMem) Get(_ context.Context, thread string) ([]wire.Message, error) { return m[thread], nil }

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

// toolResults is a thread whose only evidence is these tool results.
func toolResults(texts ...string) []wire.Message {
	var bs []wire.ContentBlock
	for i, t := range texts {
		bs = append(bs, wire.ContentBlock{Type: "tool_result", ToolUseID: string(rune('a' + i)), Content: t})
	}
	return []wire.Message{{Role: "user", Content: wire.Content{Blocks: bs}}}
}

type rig struct {
	r     *Remediator
	tools *scripted
	sink  *memSink
}

func newRig(t *testing.T, tools *scripted, mem fakeMem, tl *changes.ChangeTimeline, reg *cluster.Registry) rig {
	t.Helper()
	sink := &memSink{}
	d := Deps{
		Tools: tools, LLM: noLLM{}, Store: noStore{}, Checks: noChecks{}, Memory: mem,
		Trace:    trace.New(sink, "go", "test"),
		Timeline: func(context.Context, string) *changes.ChangeTimeline { return tl },
		Clusters: reg,
	}
	return rig{New(d), tools, sink}
}

func prop(action, ns, name string, tp map[string]any) gates.Proposal {
	m := map[string]any{"namespace": ns, "name": name}
	for k, v := range tp {
		m[k] = v
	}
	return gates.Proposal{Action: action, Namespace: ns, Name: name, ToolParams: m, Summary: action + " " + ns + "/" + name}
}

const thread = "T1"

// everyGateTool answers every read so that only the gate under test refuses.
func everyGateTool() *scripted {
	return &scripted{
		names: []string{"k8s_describe_node"},
		out: map[string]string{
			"k8s_list_deployments":    `[{"name":"web","containers":[{"name":"web","image":"reg/web:1"}]},{"name":"ghost","containers":[{"name":"ghost","image":"reg/ghost:1"}]}]`,
			"k8s_list_statefulsets":   `[]`,
			"k8s_list_daemonsets":     `[]`,
			"k8s_list_pods":           `[{"name":"web-6d4c-aaaaa","ready":true,"restarts":0,"status":"Running"},{"name":"web-6d4c-bbbbb","ready":true,"restarts":0,"status":"Running"}]`,
			"k8s_describe_node":       `{"name":"worker1","roles":["worker"],"unschedulable":false,"conditions":[{"type":"Ready","status":"True"}]}`,
			"k8s_recommend_resources": `{"recommendations":[],"idleWorkloads":[]}`,
		},
	}
}

func TestRefusalForOrderAndSkips(t *testing.T) {
	// The thread knows `web` (so the target gate passes) and nothing else.
	known := fakeMem{thread: toolResults(`{"name":"web","namespace":"app"} {"name":"worker1"}`)}
	timeline := &changes.ChangeTimeline{Namespace: "other"}
	cases := []struct {
		name     string
		p        gates.Proposal
		offer    string
		wantGate string
		userSkip bool // a user request is not refused at all by this chain
		// userGate: the gate a user request meets instead (a later gate), "" = none.
		userGate string
	}{
		{name: "kind", p: prop("k8s_rollout_restart", "app", "web", map[string]any{"kind": "statefulset"}), wantGate: "kind gate", userGate: "kind gate"},
		{name: "node", p: prop("k8s_cordon", "", "worker1", map[string]any{"node": "worker1"}), wantGate: "node gate", userSkip: true},
		{name: "replacement", p: prop("k8s_rollout_restart", "app", "web", nil), wantGate: "replacement guard", userSkip: true},
		{name: "quarantine", p: quarantine(prop("k8s_scale", "app", "web", map[string]any{"replicas": 0.0})), wantGate: "quarantine gate", userGate: "quarantine gate"},
		{name: "orphan", p: prop("k8s_delete_orphan", "app", "web", map[string]any{"kind": "configmap"}), wantGate: "orphan gate", userGate: "orphan gate"},
		{name: "rollback", p: prop("k8s_rollout_undo", "app", "web", map[string]any{"kind": "deployment", "to_revision": 1.0}), wantGate: "rollback gate", userGate: "rollback gate"},
		{name: "offer", p: prop("k8s_rollout_restart", "app", "web", nil), offer: "restart `app/api`", wantGate: "replacement guard", userGate: "offer gate"},
		{name: "target", p: prop("k8s_scale", "app", "ghost", map[string]any{"replicas": 3.0}), wantGate: "target gate", userGate: "target gate"},
		{name: "resource-fault", p: prop("k8s_set_resources", "app", "web", map[string]any{"memory_limit": "1Gi"}), wantGate: "resource-fault gate", userSkip: true},
		{name: "scale", p: prop("k8s_scale", "app", "web", map[string]any{"replicas": 4.0}), wantGate: "scale gate", userSkip: true},
		{name: "image", p: prop("k8s_set_image", "app", "web", map[string]any{"image": "reg/web:9"}), wantGate: "image gate", userGate: "image gate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rg := newRig(t, everyGateTool(), known, timeline, nil)
			got := rg.r.RefusalFor(context.Background(), c.p, RefusalContext{Thread: thread, Offer: c.offer, Labels: map[string]string{}})
			if got == nil || got.Gate != c.wantGate || got.Reason == "" {
				t.Fatalf("got %+v, want gate %q", got, c.wantGate)
			}
			u := rg.r.RefusalFor(context.Background(), c.p, RefusalContext{UserRequested: true, Thread: thread, Offer: c.offer, Labels: map[string]string{}})
			switch {
			case c.userSkip && u != nil:
				t.Fatalf("a user request must skip %s, got %+v", c.name, u)
			case !c.userSkip && (u == nil || u.Gate != c.userGate):
				t.Fatalf("user request: got %+v, want %q", u, c.userGate)
			}
		})
	}
}

func quarantine(p gates.Proposal) gates.Proposal { p.Quarantine = true; return p }

// The first refusing gate wins: this proposal trips the kind gate AND the target gate AND the image gate.
func TestFirstRefusingGateWins(t *testing.T) {
	rg := newRig(t, everyGateTool(), fakeMem{thread: toolResults(`nothing`)}, nil, nil)
	p := prop("k8s_set_image", "app", "ghost", map[string]any{"kind": "statefulset", "image": "x/y:1"})
	if got := rg.r.RefusalFor(context.Background(), p, RefusalContext{Thread: thread}); got == nil || got.Gate != "kind gate" {
		t.Fatalf("%+v", got)
	}
	// Without the kind problem the next one in order is the target gate, then the image gate.
	p.ToolParams["kind"] = "deployment"
	p.Name = "ghost"
	if got := rg.r.RefusalFor(context.Background(), p, RefusalContext{Thread: thread}); got == nil || got.Gate != "target gate" {
		t.Fatalf("%+v", got)
	}
}

// Fail directions, each as TS has them.
func TestReadersFailDirections(t *testing.T) {
	known := fakeMem{thread: toolResults(`web worker1 saturated web backlog`)}
	rc := RefusalContext{Thread: thread}
	t.Run("replacement guard fails open on a read error", func(t *testing.T) {
		tools := everyGateTool()
		tools.err = map[string]error{"k8s_list_pods": errors.New("boom")}
		rg := newRig(t, tools, known, nil, nil)
		if got := rg.r.RefusalFor(context.Background(), prop("k8s_rollout_restart", "app", "web", nil), rc); got != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("node gate fails open on a read error", func(t *testing.T) {
		tools := everyGateTool()
		tools.err = map[string]error{"k8s_describe_node": errors.New("boom")}
		rg := newRig(t, tools, known, nil, nil)
		if got := rg.r.RefusalFor(context.Background(), prop("k8s_cordon", "", "worker1", map[string]any{"node": "worker1"}), rc); got != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("kind gate: an unreadable listing refuses nothing", func(t *testing.T) {
		tools := &scripted{out: map[string]string{}}
		rg := newRig(t, tools, known, nil, nil)
		if got := rg.r.RefusalFor(context.Background(), prop("k8s_rollout_restart", "app", "web", nil), rc); got != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("kind gate: the proposed kind's listing first and, when the name is there, nothing else", func(t *testing.T) {
		tools := everyGateTool()
		rg := newRig(t, tools, known, nil, nil)
		rg.r.RefusalFor(context.Background(), prop("k8s_rollout_restart", "app", "web", nil), RefusalContext{UserRequested: true, Thread: thread})
		for _, c := range tools.calls {
			if c == "k8s_list_statefulsets" || c == "k8s_list_daemonsets" {
				t.Fatalf("read %s: %v", c, tools.calls)
			}
		}
	})
	t.Run("scale and quarantine fail closed with no thread", func(t *testing.T) {
		rg := newRig(t, everyGateTool(), nil, nil, nil)
		if got := rg.r.RefusalFor(context.Background(), prop("k8s_scale", "app", "web", map[string]any{"replicas": 3.0}), RefusalContext{}); got == nil || got.Gate != "scale gate" {
			t.Fatalf("%+v", got)
		}
		if got := rg.r.RefusalFor(context.Background(), quarantine(prop("k8s_scale", "app", "web", map[string]any{"replicas": 0.0})), RefusalContext{}); got == nil || got.Gate != "quarantine gate" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a saturated workload in the thread passes the scale gate", func(t *testing.T) {
		rg := newRig(t, everyGateTool(), known, nil, nil)
		if got := rg.r.RefusalFor(context.Background(), prop("k8s_scale", "app", "web", map[string]any{"replicas": 3.0}), rc); got != nil {
			t.Fatalf("%+v", got)
		}
	})
}

// The real k8s_recommend_resources shape: `recommendations` then `idleWorkloads`.
func TestResourceGuardsReadTheRealRecommendShape(t *testing.T) {
	rec := `{"recommendations":[{"kind":"deployment","namespace":"app","workload":"web","container":"web","replicas":1,` +
		`"current":{"memoryLimit":"256Mi"},"recommended":{"memoryLimit":"512Mi"},"flags":["oom_killed"]}],"idleWorkloads":[]}`
	tools := everyGateTool()
	tools.out["k8s_recommend_resources"] = rec
	rg := newRig(t, tools, fakeMem{thread: toolResults(`web OOMKilled`)}, nil, nil)
	got := rg.r.RefusalFor(context.Background(), prop("k8s_set_resources", "app", "web", map[string]any{"memory_limit": "256Mi", "container": "web"}), RefusalContext{Thread: thread})
	if got == nil || got.Gate != "replacement guard" {
		t.Fatalf("%+v", got)
	}
	if a := tools.args["k8s_recommend_resources"]; a["namespace"] != "app" || a["workload"] != "web" {
		t.Fatalf("%v", a)
	}
}

// ObservedText lowercases the thread's whole tool output exactly where TS observedText does, and every
// gate reads it as lowercase: a mixed-case tool result still grounds a lowercased key.
func TestObservedIsLowercasedForTheRealChain(t *testing.T) {
	mixed := fakeMem{thread: toolResults(
		`{"idleWorkloads":[{"key":"App/Deployment/Web"}]}`,
		`Web is THROTTLED, CPU Limit reached`,
		`image Reg/Web:9 is running`,
	)}
	rg := newRig(t, everyGateTool(), mixed, nil, nil)
	for _, p := range []gates.Proposal{
		quarantine(prop("k8s_scale", "app", "web", map[string]any{"replicas": 0.0, "kind": "deployment"})),
		prop("k8s_scale", "app", "web", map[string]any{"replicas": 3.0}),
		prop("k8s_set_image", "app", "web", map[string]any{"image": "reg/web:9"}),
	} {
		if got := rg.r.RefusalFor(context.Background(), p, RefusalContext{Thread: thread}); got != nil {
			t.Fatalf("%s: %+v", p.Action, got)
		}
	}
}

func TestMentionsAreRootCauseAndLabelsOnly(t *testing.T) {
	known := fakeMem{thread: toolResults(`web`)}
	rca := "*Immediate:* restart web\n*Root Cause:*\nthe certificate expired\n*Impact:* none"
	rg := newRig(t, everyGateTool(), known, nil, nil)
	p := prop("k8s_rollout_restart", "app", "web", nil)
	if got := rg.r.RefusalFor(context.Background(), p, RefusalContext{Thread: thread, RCA: rca}); got == nil || got.Gate != "replacement guard" {
		t.Fatalf("a restart only the Immediate line names: %+v", got)
	}
	if got := rg.r.RefusalFor(context.Background(), p, RefusalContext{Thread: thread, RCA: rca, Labels: map[string]string{"deployment": "web"}}); got != nil {
		t.Fatalf("a label that names the target as the fault: %+v", got)
	}
}

// TS records a refusal in proposeRemediation's callback, never inside refusalFor: RefusalFor is
// silent (replay and bench call it too), RecordRefusal is the callback's one line.
func TestRefusalIsRecordedByRecordRefusal(t *testing.T) {
	rg := newRig(t, everyGateTool(), fakeMem{thread: toolResults(`web`)}, nil, nil)
	ctx := context.Background()
	rg.r.Trace.Start(thread, nil)
	ref := rg.r.RefusalFor(ctx, prop("k8s_scale", "app", "web", map[string]any{"replicas": 3.0}), RefusalContext{Thread: thread})
	if ref == nil {
		t.Fatal("no refusal")
	}
	rg.r.Trace.Finish(ctx, thread)
	for _, r := range rg.sink.rows {
		if r.Kind == "gate" {
			t.Fatalf("RefusalFor recorded a gate: %+v", r)
		}
	}
	rg.sink.rows = nil
	rg.r.Trace.Start(thread, nil)
	rg.r.RecordRefusal(ctx, thread, ref)
	rg.r.Trace.Finish(ctx, thread)
	var gate *trace.Row
	for i, r := range rg.sink.rows {
		if r.Kind == "gate" {
			gate = &rg.sink.rows[i]
		}
	}
	if gate == nil || *gate.Name != "remediation-scale" || *gate.Outcome != "refused" || !strings.HasPrefix(ref.Reason, gate.Payload["detail"].(string)) {
		t.Fatalf("%+v", gate)
	}
}

func TestNewPanicsWithoutARequiredDependency(t *testing.T) {
	full := func() Deps {
		return Deps{Tools: &scripted{}, LLM: noLLM{}, Store: noStore{}, Checks: noChecks{}, Memory: fakeMem{},
			Timeline: func(context.Context, string) *changes.ChangeTimeline { return nil }}
	}
	New(full()) // the optional ones are nil-safe
	for name, mut := range map[string]func(*Deps){
		"Tools": func(d *Deps) { d.Tools = nil }, "LLM": func(d *Deps) { d.LLM = nil }, "Store": func(d *Deps) { d.Store = nil },
		"Checks": func(d *Deps) { d.Checks = nil }, "Memory": func(d *Deps) { d.Memory = nil }, "Timeline": func(d *Deps) { d.Timeline = nil },
	} {
		func() {
			defer func() {
				if r := recover(); r != "remediation: Deps."+name+" is required" {
					t.Errorf("%s: %v", name, r)
				}
			}()
			d := full()
			mut(&d)
			New(d)
		}()
	}
}

func TestKeyClusterIsTheThreadsOnlyInStrictMode(t *testing.T) {
	strict := &cluster.Registry{Local: "dev", Strict: true}
	bound := "stg"
	ctx := cluster.WithCluster(context.Background(), &bound)
	on := newRig(t, &scripted{}, nil, nil, strict)
	off := newRig(t, &scripted{}, nil, nil, &cluster.Registry{})
	if on.r.KeyCluster(ctx) != "stg" || on.r.KeyCluster(context.Background()) != "" || off.r.KeyCluster(ctx) != "" {
		t.Fatal("keyCluster")
	}
}
