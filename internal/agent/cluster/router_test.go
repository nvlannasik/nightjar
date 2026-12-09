package cluster

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

type fake struct {
	label       string
	tools       []string
	fail        bool
	failConnect bool
	mu          sync.Mutex
	calls       []string
	args        []map[string]any
	connected   bool
}

func (f *fake) Connect(context.Context) error {
	if f.failConnect {
		return errors.New(f.label + " connect down")
	}
	f.connected = true
	return nil
}
func (f *fake) Close() error               { return nil }
func (f *fake) Ping(context.Context) error { return nil }
func (f *fake) ListTools(context.Context) ([]llm.ToolDefinition, error) {
	var out []llm.ToolDefinition
	for _, n := range f.tools {
		out = append(out, llm.ToolDefinition{Name: n, Description: n})
	}
	return out, nil
}
func (f *fake) CallTool(_ context.Context, name string, a map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	f.args = append(f.args, a)
	if f.fail {
		return "", errors.New("timed out")
	}
	return f.label + ":" + name, nil
}

var centralTools = []string{"k8s_list_pods", "flux_reconcile", "prometheus_query", "loki_query"}

func testReg(t *testing.T) Registry {
	return mustReg(t, config.MCP{LocalCluster: "dev", SQSClusters: []config.SQSCluster{sqs("stg")}})
}

func setup(t *testing.T, stg *fake) (*fake, *Router) {
	central := &fake{label: "central", tools: centralTools}
	return central, NewRouter(central, map[string]mcpclient.Tools{"stg": stg}, testReg(t))
}

func in(name string) context.Context { return WithCluster(context.Background(), &name) }

func toolNames(t *testing.T, r *Router, ctx context.Context) []string {
	ts, err := r.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, x := range ts {
		n = append(n, x.Name)
	}
	sort.Strings(n)
	return n
}

func TestClusterToolsGoToTheThreadsCluster(t *testing.T) {
	stg := &fake{label: "stg", tools: []string{"k8s_list_pods", "k8s_describe_pod"}}
	central, r := setup(t, stg)
	if got, _ := r.CallTool(in("stg"), "k8s_list_pods", nil); got != "stg:k8s_list_pods" {
		t.Fatal(got)
	}
	if got, _ := r.CallTool(in("stg"), "prometheus_query", nil); got != "central:prometheus_query" {
		t.Fatal(got)
	}
	if got, _ := r.CallTool(in("dev"), "k8s_list_pods", nil); got != "central:k8s_list_pods" {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(stg.calls, []string{"k8s_list_pods"}) || !reflect.DeepEqual(central.calls, []string{"prometheus_query", "k8s_list_pods"}) {
		t.Fatal(stg.calls, central.calls)
	}
	if !IsClusterTool("flux_reconcile") || !IsClusterTool("k8s_x") || IsClusterTool("loki_query") || IsClusterTool("xk8s_x") {
		t.Fatal("IsClusterTool")
	}
}

func TestNoClusterNoKubernetes(t *testing.T) {
	stg := &fake{label: "stg", tools: []string{"k8s_list_pods"}}
	central, r := setup(t, stg)
	for _, ctx := range []context.Context{WithCluster(context.Background(), nil), context.Background()} {
		if got := toolNames(t, r, ctx); !reflect.DeepEqual(got, []string{"loki_query", "prometheus_query"}) {
			t.Fatal(got)
		}
		_, err := r.CallTool(ctx, "k8s_list_pods", nil)
		if err == nil || err.Error() != "no cluster is bound to this thread, so k8s_list_pods cannot run — ask which cluster (dev, stg)" {
			t.Fatal(err)
		}
	}
	if len(central.calls)+len(stg.calls) != 0 {
		t.Fatal("a call leaked")
	}
}

func TestUnknownClusterRefusedNeverCentral(t *testing.T) {
	central, r := setup(t, &fake{label: "stg"})
	_, err := r.CallTool(in("prd"), "k8s_list_pods", nil)
	if err == nil || !strings.Contains(err.Error(), `cluster "prd" is not in the registry (dev, stg)`) || len(central.calls) != 0 {
		t.Fatal(err, central.calls)
	}
	if got := toolNames(t, r, in("prd")); !reflect.DeepEqual(got, []string{"loki_query", "prometheus_query"}) {
		t.Fatal(got)
	}
}

func TestBridgeToolsDoNotShadowCentral(t *testing.T) {
	stg := &fake{label: "stg", tools: []string{"k8s_list_pods", "prometheus_query"}}
	central, r := setup(t, stg)
	ctx := in("stg")
	if got := toolNames(t, r, ctx); !reflect.DeepEqual(got, []string{"k8s_list_pods", "loki_query", "prometheus_query"}) {
		t.Fatal(got)
	}
	if got, _ := r.CallTool(ctx, "prometheus_query", nil); got != "central:prometheus_query" || len(stg.calls) != 0 || len(central.calls) != 1 {
		t.Fatal(got)
	}
}

func TestUnreachableBridgeSaysSo(t *testing.T) {
	_, r := setup(t, &fake{label: "stg", fail: true})
	_, err := r.CallTool(in("stg"), "k8s_list_pods", nil)
	if err == nil || err.Error() != "Kubernetes for stg was unreachable through its bridge: timed out" {
		t.Fatal(err)
	}
}

// A delegate inherits its lead's ctx; there is no ambient state to leak or lose.
func TestDelegateKeepsLeadsCluster(t *testing.T) {
	stg := &fake{label: "stg", tools: []string{"k8s_list_pods", "k8s_describe_pod"}}
	_, r := setup(t, stg)
	ctx := in("stg")
	var wg sync.WaitGroup
	for _, n := range []string{"k8s_list_pods", "k8s_describe_pod"} {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = r.CallTool(context.WithValue(ctx, struct{}{}, 1), n, nil) }()
	}
	wg.Wait()
	sort.Strings(stg.calls)
	if !reflect.DeepEqual(stg.calls, []string{"k8s_describe_pod", "k8s_list_pods"}) {
		t.Fatal(stg.calls)
	}
}

func TestNewMCPSingleClusterIsCentralItself(t *testing.T) {
	central := &fake{label: "central"}
	single := mustReg(t, config.MCP{})
	if NewMCP(single, central, func(Bridge) mcpclient.Tools { t.Fatal("no bridge in single-cluster mode"); return nil }) != mcpclient.Tools(central) {
		t.Fatal("not central")
	}
	if _, ok := NewMCP(testReg(t), central, func(Bridge) mcpclient.Tools { return &fake{} }).(*Router); !ok {
		t.Fatal("not a router")
	}
}

func TestPingIsCentralConnectSurvivesDeadBridge(t *testing.T) {
	central, r := setup(t, &fake{label: "stg", failConnect: true})
	if err := r.Connect(context.Background()); err != nil || !central.connected {
		t.Fatal(err, central.connected)
	}
	if r.Ping(context.Background()) != nil || r.Close() != nil {
		t.Fatal("ping/close")
	}
}

func TestCentralQueriesHeldToCurrentCluster(t *testing.T) {
	central := &fake{label: "central", tools: centralTools}
	r := NewRouter(central, nil, testReg(t))
	orig := map[string]any{"query": "up", "time": "1"}
	_, _ = r.CallTool(in("stg"), "prometheus_query", orig)
	_, _ = r.CallTool(in("stg"), "loki_query_range", map[string]any{"query": `{app="x"} |= "e"`})
	_, _ = r.CallTool(in("stg"), "prometheus_get_rules", map[string]any{"query": "up"})
	_, _ = r.CallTool(WithCluster(context.Background(), nil), "prometheus_query", map[string]any{"query": "up"})
	_, _ = r.CallTool(in("stg"), "prometheus_query", map[string]any{"query": `up{cluster="dev"}`})
	want := []map[string]any{
		{"query": `up{cluster="stg"}`, "time": "1"},
		{"query": `{cluster="stg", app="x"} |= "e"`},
		{"query": "up"}, {"query": "up"}, {"query": `up{cluster="dev"}`},
	}
	if !reflect.DeepEqual(central.args, want) {
		t.Fatalf("%v", central.args)
	}
	if orig["query"] != "up" {
		t.Fatal("caller's args mutated")
	}
}

func TestNewMCPHandsEachBridgeAsWritten(t *testing.T) {
	reg := mustReg(t, config.MCP{LocalCluster: "dev", SQSClusters: []config.SQSCluster{{Name: "prd", RequestQueue: "q.fifo"}}, HTTPClusters: []config.HTTPCluster{httpc("stg")}})
	var seen []Bridge
	NewMCP(reg, &fake{}, func(b Bridge) mcpclient.Tools { seen = append(seen, b); return &fake{} })
	if !reflect.DeepEqual(seen, []Bridge{{Name: "prd", RequestQueue: "q.fifo"}, {Name: "stg", URL: "http://10.10.10.105:30300/mcp"}}) {
		t.Fatal(seen)
	}
}

// wiring.test.ts "mcpTools in strict mode lists the local cluster's tools".
func TestLocalToolsSeesLocalOutsideAnyCluster(t *testing.T) {
	_, r := setup(t, &fake{label: "stg"})
	ts, _ := LocalTools(context.Background(), testReg(t), r)
	var has bool
	for _, x := range ts {
		has = has || x.Name == "k8s_list_pods"
	}
	if !has {
		t.Fatal("no k8s_list_pods")
	}
}

// wiring.test.ts "an unbound thread offers no Kubernetes tool and is told to ask" (the router half).
func TestUnboundThreadNoKubernetesToolAndNote(t *testing.T) {
	_, r := setup(t, &fake{label: "stg", tools: []string{"k8s_list_pods"}})
	for _, n := range toolNames(t, r, WithCluster(context.Background(), nil)) {
		if IsClusterTool(n) {
			t.Fatal(n)
		}
	}
	if !strings.Contains(Note(NoteState{Reason: "unbound"}, testReg(t)), "ask which cluster") && !strings.Contains(Note(NoteState{Reason: "unbound"}, testReg(t)), "then ask which cluster") {
		t.Fatal("note")
	}
}
