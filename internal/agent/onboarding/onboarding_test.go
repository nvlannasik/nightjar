package onboarding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/response"
)

type golden struct {
	Assemble []struct {
		Name      string                                 `json:"name"`
		Inventory Inventory                              `json:"inventory"`
		Graph     map[string][]struct{ From, To string } `json:"graph"`
		Locate    []struct {
			PathPrefix string          `json:"pathPrefix"`
			Payload    json.RawMessage `json:"payload"`
		} `json:"locate"`
		At        string          `json:"at"`
		Model     json.RawMessage `json:"model"`
		Text      string          `json:"text"`
		TextAll   string          `json:"textAll"`
		TextOther string          `json:"textOther"`
		Facts     []string        `json:"facts"`
	} `json:"assemble"`
	Names []struct {
		Text  string   `json:"text"`
		Names []string `json:"names"`
		Want  *string  `json:"want"`
	} `json:"names"`
	Build []struct {
		Inventory json.RawMessage `json:"inventory"`
		Calls     []struct {
			P     *string          `json:"p"`
			N     int              `json:"n"`
			First sqsgitops.Target `json:"first"`
			Last  sqsgitops.Target `json:"last"`
		} `json:"calls"`
		Unknowns []string `json:"unknowns"`
		Snapshot Snapshot `json:"snapshot"`
	} `json:"build"`
}

func load(t *testing.T) golden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestAssembleGoldenAgainstTS(t *testing.T) {
	g := load(t)
	if len(g.Assemble) != 5 {
		t.Fatalf("golden has %d cases, want 5: the set was changed or truncated", len(g.Assemble))
	}
	for _, c := range g.Assemble {
		t.Run(c.Name, func(t *testing.T) {
			in := AssembleInput{Inventory: c.Inventory, At: c.At}
			if c.Graph != nil {
				in.HasGraph, in.Graph = true, correlation.CallGraph{}
				for ns, es := range c.Graph {
					for _, e := range es {
						in.Graph[ns] = append(in.Graph[ns], correlation.Edge{From: e.From, To: e.To})
					}
				}
			}
			if c.Locate != nil {
				in.HasLocate = true
				for _, l := range c.Locate {
					o := LocateOutcome{PathPrefix: l.PathPrefix}
					var e struct{ Error string }
					_ = json.Unmarshal(l.Payload, &e)
					if e.Error != "" {
						o.Err = e.Error
					} else if err := json.Unmarshal(l.Payload, &o.Payload); err != nil {
						t.Fatal(err)
					}
					in.Locate = append(in.Locate, o)
				}
			}
			m := AssembleModel(in)
			got, err := response.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var want bytes.Buffer
			_ = json.Compact(&want, c.Model)
			if string(got) != want.String() {
				t.Fatalf("model\n got %s\nwant %s", got, want.String())
			}
			for name, pair := range map[string][2]string{"text": {RenderModelText(m, "sample-apps"), c.Text}, "all": {RenderModelText(m, ""), c.TextAll}, "other": {RenderModelText(m, "postgresql"), c.TextOther}} {
				if pair[0] != pair[1] {
					t.Fatalf("%s\n got %q\nwant %q", name, pair[0], pair[1])
				}
			}
			if f := FlowFacts(m, "sample-apps"); !reflect.DeepEqual(f, append([]string(nil), c.Facts...)) && !(len(f) == 0 && len(c.Facts) == 0) {
				t.Fatalf("facts %v want %v", f, c.Facts)
			}
		})
	}
}

func TestNamespaceNamedGolden(t *testing.T) {
	g := load(t)
	if len(g.Names) != 10 {
		t.Fatalf("golden has %d cases, want 10: the set was changed or truncated", len(g.Names))
	}
	for _, c := range g.Names {
		want := ""
		if c.Want != nil {
			want = *c.Want
		}
		if got := NamespaceNamed(c.Text, c.Names); got != want {
			t.Errorf("%q: got %q want %q", c.Text, got, want)
		}
	}
}

type fakeTools struct {
	mu    sync.Mutex
	inv   string
	err   error
	calls []map[string]any
}

func (f *fakeTools) Connect(context.Context) error                           { return nil }
func (f *fakeTools) Close() error                                            { return nil }
func (f *fakeTools) Ping(context.Context) error                              { return nil }
func (f *fakeTools) ListTools(context.Context) ([]llm.ToolDefinition, error) { return nil, nil }
func (f *fakeTools) CallTool(_ context.Context, name string, a map[string]any) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, a)
	f.mu.Unlock()
	if name == "prometheus_query" {
		return `{"resultType":"vector","result":[]}`, nil
	}
	return f.inv, f.err
}

type fakeLocator struct {
	mu    sync.Mutex
	calls []struct {
		prefix string
		n      int
		first  sqsgitops.Target
		last   sqsgitops.Target
	}
	err error
}

func (l *fakeLocator) Locate(_ context.Context, ts []sqsgitops.Target, prefix string) (sqsgitops.Payload, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, struct {
		prefix string
		n      int
		first  sqsgitops.Target
		last   sqsgitops.Target
	}{prefix, len(ts), ts[0], ts[len(ts)-1]})
	return sqsgitops.Payload{OK: true, Op: "locate", Revision: "abc"}, l.err
}

func sources(f *fakeTools, loc Locator) Sources {
	return Sources{
		Tools: f, Graphs: correlation.NewGraphs(f, cluster.Registry{}), Locator: loc,
		Overlay: func(_ context.Context, hr sqsgitops.HelmRef) (string, bool) { return "apps/dev/applications", true },
		Now:     func() time.Time { return time.UnixMilli(1000) },
	}
}

func TestBuildChunksAndGroupsByPrefixAgainstTS(t *testing.T) {
	g := load(t).Build[0]
	f := &fakeTools{inv: string(g.Inventory)}
	loc := &fakeLocator{}
	s := sources(f, loc)
	s.Overlay = func(_ context.Context, hr sqsgitops.HelmRef) (string, bool) {
		n := 0
		for _, c := range hr.Name[1:] {
			n = n*10 + int(c-'0')
		}
		if n%2 == 1 {
			return "apps/stg", true
		}
		return "apps/dev", true
	}
	m := BuildClusterModel(context.Background(), s, "", "big")
	if m == nil {
		t.Fatal("nil model")
	}
	type call struct {
		P           string
		N           int
		First, Last sqsgitops.Target
	}
	var got, want []call
	for _, c := range loc.calls {
		got = append(got, call{c.prefix, c.n, c.first, c.last})
	}
	for _, c := range g.Calls {
		want = append(want, call{*c.P, c.N, c.First, c.Last})
	}
	less := func(s []call) {
		sort.Slice(s, func(i, j int) bool { return s[i].P+s[i].First.Name < s[j].P+s[j].First.Name })
	}
	less(got)
	less(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("locate calls\n got %v\nwant %v", got, want)
	}
	for _, c := range loc.calls {
		if c.n > LocateMaxTargets {
			t.Fatal("chunk over the ceiling")
		}
	}
	if m.Unknowns == nil || !reflect.DeepEqual(m.Unknowns, g.Unknowns) {
		t.Fatalf("unknowns %v want %v", m.Unknowns, g.Unknowns)
	}
}

func TestBuildLocateCurrentAndFailOpen(t *testing.T) {
	g := load(t).Build[0]
	loc := &fakeLocator{}
	BuildClusterModel(context.Background(), sources(&fakeTools{inv: string(g.Inventory)}, loc), "", "big")
	// w3 has 0 desired replicas: 0 is a real count, not "unset"; w4 has no image
	var inv Inventory
	_ = json.Unmarshal(g.Inventory, &inv)
	if inv.Namespaces[0].Workloads[3].Desired == nil || *inv.Namespaces[0].Workloads[3].Desired != 0 {
		t.Fatal("fixture")
	}
	f := &fakeTools{inv: "Error: forbidden"}
	if BuildClusterModel(context.Background(), sources(f, nil), "", "") != nil {
		t.Fatal("an unreadable inventory is nil")
	}
	f = &fakeTools{inv: string(g.Inventory)}
	m := BuildClusterModel(context.Background(), sources(f, &fakeLocator{err: errors.New("GitOps SQS timeout")}), "", "big")
	if !contains(m.Unknowns, "could not locate HelmRelease files under apps/dev/applications: GitOps SQS timeout") {
		t.Fatalf("%v", m.Unknowns)
	}
	m = BuildClusterModel(context.Background(), sources(f, nil), "", "big")
	if !contains(m.Unknowns, "GitOps is not configured — where-to-change is unavailable") {
		t.Fatalf("%v", m.Unknowns)
	}
}

func TestOffLocalClusterNeverLocatesWithoutPrefix(t *testing.T) {
	g := load(t).Build[0]
	f := &fakeTools{inv: string(g.Inventory)}
	loc := &fakeLocator{}
	s := sources(f, loc)
	s.Reg = cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}
	s.Overlay = nil
	m := BuildClusterModel(context.Background(), s, "stg", "big")
	if len(loc.calls) != 0 {
		t.Fatal("a locate went out with no overlay prefix for a non-local cluster")
	}
	if !contains(m.Unknowns, "could not locate HelmRelease files under the default prefix: cannot tell which overlay in the repository is stg's") {
		t.Fatalf("%v", m.Unknowns)
	}
	if BuildClusterModel(context.Background(), s, "dev", "big") == nil || len(loc.calls) == 0 {
		t.Fatal("the local cluster keeps the default prefix")
	}
}

func TestInventoryArgs(t *testing.T) {
	f := &fakeTools{inv: "x"}
	s := sources(f, nil)
	BuildClusterModel(context.Background(), s, "", "")
	BuildClusterModel(context.Background(), s, "", "apps")
	var inv []map[string]any
	for _, c := range f.calls {
		if _, q := c["query"]; !q {
			inv = append(inv, c)
		}
	}
	if !reflect.DeepEqual(inv, []map[string]any{{"detail": true}, {"namespace": "apps"}}) {
		t.Fatalf("%v", inv)
	}
}

func TestTourNamespace(t *testing.T) {
	f := &fakeTools{inv: `{"namespaces":[{"name":"sample-apps"},{"name":"monitoring"}]}`}
	if got := TourNamespace(context.Background(), f, "jelasin sampe-app dong"); got != "sample-apps" {
		t.Fatal(got)
	}
	if TourNamespace(context.Background(), &fakeTools{inv: "Error: x"}, "sample-apps") != "" || TourNamespace(context.Background(), &fakeTools{err: errors.New("x")}, "sample-apps") != "" {
		t.Fatal("unreadable inventory names no namespace")
	}
}

func TestCache(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(0, 0)
	builds := 0
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	set := func(d time.Duration) { mu.Lock(); now = time.Unix(0, 0).Add(d); mu.Unlock() }
	var count func() int = func() int { mu.Lock(); defer mu.Unlock(); return builds }
	c := NewClusterModelCache(func(_ context.Context, cl, ns string) *ClusterModel {
		mu.Lock()
		builds++
		n := builds
		mu.Unlock()
		return &ClusterModel{Snapshot: Snapshot{At: cl + "/" + ns + "/" + string(rune('0'+n))}}
	}, 0, clock)
	ctx := context.Background()
	if c.Peek(ctx, "dev", "a") != nil {
		t.Fatal("cold peek is nil")
	}
	waitFor(t, func() bool { return count() == 1 })
	if m := c.Get(ctx, "dev", "a"); m.Snapshot.At != "dev/a/1" {
		t.Fatal(m.Snapshot.At)
	}
	set(299_999 * time.Millisecond)
	c.Get(ctx, "dev", "a")
	if count() != 1 {
		t.Fatal("warm within 5 min")
	}
	set(300_001 * time.Millisecond)
	if m := c.Get(ctx, "dev", "a"); m.Snapshot.At != "dev/a/1" {
		t.Fatal("stale is served while the rebuild runs")
	}
	waitFor(t, func() bool { return count() == 2 })
	waitFor(t, func() bool { m := c.Peek(ctx, "dev", "a"); return m != nil && m.Snapshot.At == "dev/a/2" })
	// per cluster and per scope
	if m := c.Get(ctx, "stg", "a"); m.Snapshot.At[:5] != "stg/a" {
		t.Fatal(m.Snapshot.At)
	}
	if m := c.Get(ctx, "dev", ""); m.Snapshot.At[:5] != "dev//" {
		t.Fatal(m.Snapshot.At)
	}
}

func TestCacheFailedRebuildKeepsLastGood(t *testing.T) {
	var mu sync.Mutex
	fail := false
	now := time.Unix(0, 0)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	c := NewClusterModelCache(func(context.Context, string, string) *ClusterModel {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return nil
		}
		return &ClusterModel{Snapshot: Snapshot{At: "good"}}
	}, time.Minute, clock)
	ctx := context.Background()
	c.Get(ctx, "", "")
	mu.Lock()
	fail, now = true, now.Add(time.Hour)
	mu.Unlock()
	if m := c.Get(ctx, "", ""); m == nil || m.Snapshot.At != "good" {
		t.Fatal("stale good model served")
	}
	time.Sleep(20 * time.Millisecond)
	if m := c.Get(ctx, "", ""); m == nil || m.Snapshot.At != "good" {
		t.Fatal("a failed rebuild must keep the last good model")
	}
	if NewClusterModelCache(func(context.Context, string, string) *ClusterModel { return nil }, 0, nil).Get(ctx, "x", "") != nil {
		t.Fatal("cold failure is nil")
	}
}

func TestPeekNeverWaits(t *testing.T) {
	release := make(chan struct{})
	c := NewClusterModelCache(func(context.Context, string, string) *ClusterModel { <-release; return &ClusterModel{} }, 0, nil)
	done := make(chan struct{})
	go func() { c.Peek(context.Background(), "", ""); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Peek waited for the build")
	}
	close(release)
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition never held")
}

func TestValidateDropsAndMerges(t *testing.T) {
	wl := func(id string) Node {
		return Node{ID: id, Kind: "workload", Namespace: "a", Name: id[5:], WorkloadKind: "Deployment"}
	}
	ev := func(q string) []Evidence { return []Evidence{{Type: "metric", Query: q}} }
	v := Validate(&ClusterModel{Nodes: []Node{wl("wl/a/x"), wl("wl/a/y")}, Edges: []Edge{
		{From: "wl/a/x", To: "wl/a/y", Kind: "calls", Certainty: "observed", Evidence: ev("q1")},
		{From: "wl/a/x", To: "wl/a/y", Kind: "calls", Certainty: "observed", Evidence: ev("q2")},
		{From: "wl/a/x", To: "wl/a/nope", Kind: "calls", Certainty: "observed", Evidence: ev("q")},
		{From: "wl/a/y", To: "wl/a/x", Kind: "depends", Certainty: "configured"},
	}})
	if len(v.Edges) != 1 || len(v.Edges[0].Evidence) != 2 || len(v.Unknowns) != 2 {
		t.Fatalf("%+v", v)
	}
}

func TestHungBuildIsAbandonedAndKeyRefreshes(t *testing.T) {
	var mu sync.Mutex
	hang := true
	c := NewClusterModelCache(func(context.Context, string, string) *ClusterModel {
		mu.Lock()
		h := hang
		mu.Unlock()
		if h {
			select {} // never returns, ignores ctx
		}
		return &ClusterModel{Snapshot: Snapshot{At: "ok"}}
	}, 0, nil)
	c.buildTimeout = 30 * time.Millisecond
	ctx := context.Background()
	if c.Get(ctx, "", "") != nil {
		t.Fatal("a hung cold build gives nil once it times out")
	}
	mu.Lock()
	hang = false
	mu.Unlock()
	if m := c.Get(ctx, "", ""); m == nil || m.Snapshot.At != "ok" {
		t.Fatal("the key must refresh after the timeout")
	}
}

type panicLocator struct{}

func (panicLocator) Locate(context.Context, []sqsgitops.Target, string) (sqsgitops.Payload, error) {
	panic("locate blew up")
}

// graphPanics is the MCP client whose call-graph query panics.
type graphPanics struct{ *fakeTools }

func (g graphPanics) CallTool(c context.Context, name string, a map[string]any) (string, error) {
	if name == "prometheus_query" {
		panic("graph blew up")
	}
	return g.fakeTools.CallTool(c, name, a)
}

// I4: the call-graph read and the locate chunks run on goroutines of their own; a panic in either is a
// failed source of the model (no graph, an unknowns line), never the pod's death.
func TestAPanickingSourceFailsOpenNotTheProcess(t *testing.T) {
	g := load(t).Build[0]
	f := graphPanics{&fakeTools{inv: string(g.Inventory)}}
	s := Sources{Tools: f, Graphs: correlation.NewGraphs(f, cluster.Registry{}), Locator: panicLocator{},
		Overlay: func(context.Context, sqsgitops.HelmRef) (string, bool) { return "apps/dev/applications", true },
		Now:     func() time.Time { return time.UnixMilli(1000) }}
	m := BuildClusterModel(context.Background(), s, "", "big")
	if m == nil {
		t.Fatal("nil model")
	}
	if !contains(m.Unknowns, "could not locate HelmRelease files under apps/dev/applications: onboarding locate panicked: locate blew up") {
		t.Fatalf("%v", m.Unknowns)
	}
}
