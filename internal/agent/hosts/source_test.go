package hosts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

type fakeSource struct {
	lowest     map[string][]*int
	lowestErr  error
	hosts      []vm.VMHostRow
	hostsErr   error
	actionsErr error
	tool       func(ctx context.Context, cluster, name string, args map[string]any) (string, error)
}

func (f *fakeSource) Hosts(context.Context) ([]vm.VMHostRow, error) { return f.hosts, f.hostsErr }
func (f *fakeSource) RecentActions(context.Context, int) ([]vm.VMActionRow, error) {
	return nil, f.actionsErr
}
func (f *fakeSource) History(context.Context, string, int) ([]vm.StoredPoint, error) { return nil, nil }
func (f *fakeSource) LowestWeek(context.Context, []string, time.Time) (map[string][]*int, error) {
	return f.lowest, f.lowestErr
}
func (f *fakeSource) Tool(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
	return f.tool(ctx, cluster, name, args)
}

// healthy answers like a cluster with three nodes and every Lease held by node-a.
func healthy(_ context.Context, _, name string, args map[string]any) (string, error) {
	switch name {
	case "k8s_list_nodes":
		return `[{"name":"node-a","status":"True"},{"name":"node-b","status":"True"},{"name":"node-c","status":"True"}]`, nil
	case "k8s_node_pods":
		return `{"podsTotal":3,"allocatable":{"memory":"1000Mi"},"usage":{"podsWorkingSet":"100Mi"}}`, nil
	case "k8s_get_resource":
		return `{"spec":{"holderIdentity":"node-a_abc"}}`, nil
	}
	return "", fmt.Errorf("unexpected tool %s %v", name, args)
}

func read(t *testing.T, in Input, name string) ClusterRead {
	t.Helper()
	for _, c := range in.Clusters {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no cluster %s in %+v", name, in.Clusters)
	return ClusterRead{}
}

func TestLoadReadsEachClusterUnderItsOwnName(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		mu.Lock()
		asked = append(asked, cluster+" "+name+fmt.Sprint(args["name"]))
		mu.Unlock()
		return healthy(ctx, cluster, name, args)
	}}
	in := Load(t.Context(), src, Clusters{Names: []string{"dev", "stg"}, Local: "dev"}, time.Second)
	if len(in.Clusters) != 2 || in.Local != "dev" || len(in.Unavailable) != 0 {
		t.Fatalf("%+v", in)
	}
	dev := read(t, in, "dev")
	if !dev.Answered || len(dev.Nodes) != 3 || len(dev.NodePods) != 3 || dev.Leases["plndr-cp-lock"] != "node-a_abc" || len(dev.Leases) != 3 {
		t.Errorf("dev: %+v", dev)
	}
	for _, a := range asked {
		if !strings.HasPrefix(a, "dev ") && !strings.HasPrefix(a, "stg ") {
			t.Errorf("a call without a cluster: %q", a)
		}
	}
	if !slices.Contains(asked, "stg k8s_get_resourcekube-scheduler") || !slices.Contains(asked, "dev k8s_node_podsnode-c") {
		t.Errorf("asked %v", asked)
	}
}

func TestLoadWithoutARegistryIsOneClusterNamedLocal(t *testing.T) {
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		if cluster != LocalName {
			t.Errorf("cluster %q", cluster)
		}
		return healthy(ctx, cluster, name, args)
	}}
	in := Load(t.Context(), src, Clusters{}, time.Second)
	if in.Local != LocalName || len(in.Clusters) != 1 || in.Clusters[0].Name != LocalName || !in.Clusters[0].Answered {
		t.Fatalf("%+v", in)
	}
}

// A cluster whose tools never return (a fake that does not even look at its context) is unreachable after
// perCluster, the other one is whole, and Load is back within perCluster plus a second.
func TestLoadAClusterThatNeverAnswersIsUnreachableAndTheOthersAreWhole(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		if cluster == "stg" {
			<-stuck
			return "[]", nil
		}
		return healthy(ctx, cluster, name, args)
	}}
	start := time.Now()
	in := Load(t.Context(), src, Clusters{Names: []string{"dev", "stg"}, Local: "dev"}, 150*time.Millisecond)
	if d := time.Since(start); d > 150*time.Millisecond+time.Second {
		t.Fatalf("Load took %s", d)
	}
	stg := read(t, in, "stg")
	if stg.Answered || len(stg.Nodes) != 0 || !slices.Equal(stg.Unavailable, []string{"stg: did not answer within 0.15s"}) {
		t.Errorf("stg: %+v", stg)
	}
	if dev := read(t, in, "dev"); !dev.Answered || len(dev.NodePods) != 3 || len(dev.Unavailable) != 0 {
		t.Errorf("dev: %+v", dev)
	}
	if !slices.Equal(in.Unavailable, stg.Unavailable) {
		t.Errorf("unavailable: %v", in.Unavailable)
	}
	m := Build(in)
	if m.Clusters[0].Name != "dev" || !m.Clusters[0].Reachable || m.Clusters[1].Reachable || *m.Clusters[1].Note != "did not answer within 0.15s" {
		t.Errorf("model: %+v", m.Clusters)
	}
}

// What a tool says when it fails is text, not a Go error; it is a line of Unavailable and costs that read only.
func TestLoadToolErrorTextIsALineNotAPanic(t *testing.T) {
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		switch {
		case name == "k8s_node_pods" && args["name"] == "node-b":
			return "Error: prometheus down " + strings.Repeat("x", 300), nil
		case name == "k8s_node_pods" && args["name"] == "node-c":
			return "null", nil
		case args["name"] == "kube-scheduler":
			return "", errors.New("forbidden")
		case args["name"] == "plndr-cp-lock":
			return "", nil // an empty answer says nothing
		}
		return healthy(ctx, cluster, name, args)
	}}
	r := read(t, Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second), "dev")
	want := "dev: k8s_node_pods node-b: Error: prometheus down " + strings.Repeat("x", 160-len("Error: prometheus down "))
	if !r.Answered || len(r.Nodes) != 3 || len(r.NodePods) != 1 || r.NodePods["node-a"] == nil {
		t.Errorf("the rest of the cluster must stay whole: %+v", r)
	}
	if !slices.Equal(r.Unavailable, []string{"dev: Lease kube-scheduler: forbidden", want, "dev: k8s_node_pods node-c: null"}) {
		t.Errorf("unavailable: %q", r.Unavailable)
	}
}

func TestLoadAFailedLeaseCostsThatBadgeOnly(t *testing.T) {
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		if args["name"] == "kube-scheduler" {
			return "Error: leases is forbidden", nil
		}
		return healthy(ctx, cluster, name, args)
	}}
	r := read(t, Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second), "dev")
	if _, ok := r.Leases["kube-scheduler"]; ok || len(r.Leases) != 2 || !r.Answered || len(r.NodePods) != 3 {
		t.Errorf("%+v", r)
	}
	if len(r.Unavailable) != 1 || !strings.HasPrefix(r.Unavailable[0], "dev: Lease kube-scheduler: Error: leases") {
		t.Errorf("%q", r.Unavailable)
	}
}

func TestLoadALeaseNobodyHoldsIsNoBadge(t *testing.T) {
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		switch args["name"] {
		case "kube-scheduler":
			return `{"spec":{"holderIdentity":""}}`, nil
		case "kube-controller-manager":
			return `{"spec":{"holderIdentity":7}}`, nil
		case "plndr-cp-lock":
			return `{"spec":{}}`, nil
		}
		return healthy(ctx, cluster, name, args)
	}}
	r := read(t, Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second), "dev")
	if len(r.Leases) != 0 || len(r.Unavailable) != 0 {
		t.Errorf("%+v", r)
	}
}

func TestLoadAnAnswerThatIsNotAListIsNoAnswer(t *testing.T) {
	src := &fakeSource{tool: func(context.Context, string, string, map[string]any) (string, error) { return `{"error":"x"}`, nil }}
	r := read(t, Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second), "dev")
	if r.Answered || len(r.Nodes) != 0 {
		t.Errorf("%+v", r)
	}
}

func TestLoadAtMostSixNodePodsCallsRunAtOncePerCluster(t *testing.T) {
	var now, peak atomic.Int32
	nodes := make([]string, 20)
	for i := range nodes {
		nodes[i] = fmt.Sprintf(`{"name":"n%d"}`, i)
	}
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		if name == "k8s_list_nodes" {
			return "[" + strings.Join(nodes, ",") + "]", nil
		}
		if name != "k8s_node_pods" {
			return "{}", nil
		}
		n := now.Add(1)
		defer now.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(10 * time.Millisecond)
		return "{}", nil
	}}
	r := read(t, Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, 10*time.Second), "dev")
	if len(r.NodePods) != 20 {
		t.Fatalf("%d pods reads", len(r.NodePods))
	}
	if p := peak.Load(); p != 6 {
		t.Errorf("peak %d in flight, want exactly 6", p)
	}
}

// After a timed-out read ends nothing of it is left running: not the read, not what it started.
func TestLoadLeavesNoGoroutineAfterATimedOutReadEnds(t *testing.T) {
	before := runtime.NumGoroutine()
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		<-ctx.Done() // returns when Load's budget for the cluster ends
		return "", ctx.Err()
	}}
	in := Load(t.Context(), src, Clusters{Names: []string{"dev", "stg"}, Local: "dev"}, 50*time.Millisecond)
	if read(t, in, "dev").Answered {
		t.Fatal("answered")
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		buf := make([]byte, 1<<16)
		t.Fatalf("%d goroutines before, %d after:\n%s", before, after, buf[:runtime.Stack(buf, true)])
	}
}

func TestLoadAFailedDatabaseReadIsALineWithoutItsError(t *testing.T) {
	src := &fakeSource{hostsErr: errors.New("connection to server at 10.0.0.9 failed"), actionsErr: errors.New("boom"), tool: healthy}
	in := Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second)
	if !slices.Equal(in.Unavailable, []string{"host snapshots: could not be read", "host actions: could not be read"}) {
		t.Errorf("%q", in.Unavailable)
	}
	if in.Hosts == nil || in.Actions == nil || !read(t, in, "dev").Answered {
		t.Errorf("the rest must be whole, and lists never nil: %+v", in)
	}
}

func TestLoadAHostsReadThatNeverReturnsIsALine(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	src := &fakeSource{tool: healthy}
	src.hosts = nil
	in := Load(t.Context(), &blockedHosts{src, stuck}, Clusters{Names: []string{"dev"}, Local: "dev"}, 100*time.Millisecond)
	if len(in.Unavailable) != 1 || in.Unavailable[0] != "host snapshots: did not answer within 0.1s" || !read(t, in, "dev").Answered {
		t.Errorf("%q", in.Unavailable)
	}
}

type blockedHosts struct {
	*fakeSource
	stuck chan struct{}
}

func (b *blockedHosts) Hosts(context.Context) ([]vm.VMHostRow, error) {
	<-b.stuck
	return nil, nil
}

// A transport error names the URL it called, and a URL may carry a token in its query or as its user name
// (Go's url.Error hides only a password). Redacted before the cut to length, so a cut cannot leave a part.
func TestLoadRedactsTheURLsInAFailedRead(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	src := &fakeSource{tool: func(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
		switch {
		case name == "k8s_node_pods" && args["name"] == "node-a":
			return "", errors.New(`Post "http://127.0.0.1:41099/mcp?token=QUERYSECRET": EOF`)
		case name == "k8s_node_pods" && args["name"] == "node-b":
			return "", errors.New(strings.Repeat("x", 120) + ` Post "http://USERTOKEN1234567@h.test/mcp": EOF`) // the cut falls inside the user info
		case name == "k8s_node_pods":
			return "<a href=http://h.test/?k=PAGESECRET>bad gateway</a>", nil
		}
		return healthy(ctx, cluster, name, args)
	}}
	r := read(t, Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second), "dev")
	all := strings.Join(r.Unavailable, "\n")
	for _, secret := range []string{"QUERYSECRET", "USERTOKEN", "PAGESECRET"} {
		if strings.Contains(all, secret) {
			t.Errorf("%s reached %q", secret, all)
		}
	}
	if len(r.Unavailable) != 3 || !strings.Contains(all, "http://127.0.0.1:41099/mcp") {
		t.Errorf("unavailable: %q", r.Unavailable)
	}
	if !strings.Contains(logs.String(), "QUERYSECRET") || strings.Count(logs.String(), `"level":"WARN"`) < 2 {
		t.Errorf("the raw error belongs in the log, once per failed read: %s", logs.String())
	}
}

type panicHosts struct{ fakeSource }

func (panicHosts) Hosts(context.Context) ([]vm.VMHostRow, error) { panic("boom") }

func TestLoadASourceThatPanicsIsThatReadsFailureNotTheProcess(t *testing.T) {
	src := &panicHosts{fakeSource{tool: func(ctx context.Context, c, n string, a map[string]any) (string, error) {
		if n == "k8s_node_pods" {
			panic("boom")
		}
		return healthy(ctx, c, n, a)
	}}}
	in := Load(context.Background(), src, Clusters{}, time.Second)
	if len(in.Unavailable) < 2 || !strings.Contains(strings.Join(in.Unavailable, "|"), "host snapshots: could not be read") {
		t.Errorf("%v", in.Unavailable)
	}
}

// HostsUnread tells "the host rows could not be read" from "there are none", which the cards word differently.
func TestHostsUnreadIsSetOnlyWhenTheHostRowsFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{"read": {nil, false}, "failed": {errors.New("db down"), true}} {
		src := &fakeSource{hostsErr: tc.err, tool: healthy}
		if got := Load(t.Context(), src, Clusters{}, time.Second).HostsUnread; got != tc.want {
			t.Errorf("%s: HostsUnread = %v", name, got)
		}
	}
	src := &fakeSource{actionsErr: errors.New("db down"), tool: healthy}
	if Load(t.Context(), src, Clusters{}, time.Second).HostsUnread {
		t.Error("a failed actions read says nothing about the host rows")
	}
}

// The week of lowest memory is one more read of the database: when it fails the fleet still answers, with no week
// for any host and one line saying so, and the error stays in the log.
func TestLoadAFailedLowestReadLeavesTheFleetWhole(t *testing.T) {
	src := &fakeSource{hosts: []vm.VMHostRow{{Name: "node-b"}}, lowestErr: errors.New("connection to server at 10.0.0.9 failed"), tool: healthy}
	in := Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second)
	if !slices.Equal(in.Unavailable, []string{"host memory history: could not be read"}) || len(in.Hosts) != 1 || len(in.Lowest) != 0 {
		t.Errorf("%q %v %v", in.Unavailable, in.Hosts, in.Lowest)
	}
	m := Build(in)
	for _, g := range m.Clusters {
		for _, c := range g.Cards {
			if c.Lowest7d == nil || len(c.Lowest7d) != 0 {
				t.Errorf("%s: %v", c.ID, c.Lowest7d)
			}
		}
	}
	src.lowestErr, src.lowest = nil, map[string][]*int{"node-b": make([]*int, 28)}
	in = Load(t.Context(), src, Clusters{Names: []string{"dev"}, Local: "dev"}, time.Second)
	for _, c := range append(Build(in).Standalone, Build(in).Clusters[0].Cards...) {
		if c.ID == "node-b" && len(c.Lowest7d) != 28 {
			t.Errorf("%s: %d values", c.ID, len(c.Lowest7d))
		}
	}
}
