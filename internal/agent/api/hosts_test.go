package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

// hostsFake is the hosts source: rows, history and a tool answer per cluster, and a count of what was read.
type hostsFake struct {
	mu         sync.Mutex
	hosts      []vm.VMHostRow
	actions    []vm.VMActionRow
	points     []vm.StoredPoint
	lowest     map[string][]*int
	historyErr error
	tool       func(ctx context.Context, cluster, name string, args map[string]any) (string, error)
	hostReads  int
	histReads  []string
	block      chan struct{} // when set, Hosts waits for it
}

func (f *hostsFake) Hosts(ctx context.Context) ([]vm.VMHostRow, error) {
	f.mu.Lock()
	f.hostReads++
	b := f.block
	f.mu.Unlock()
	if b != nil {
		select {
		case <-b:
		case <-ctx.Done():
		}
	}
	return f.hosts, nil
}

func (f *hostsFake) RecentActions(context.Context, int) ([]vm.VMActionRow, error) {
	return f.actions, nil
}

func (f *hostsFake) History(_ context.Context, host string, _ int) ([]vm.StoredPoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.histReads = append(f.histReads, host)
	return f.points, f.historyErr
}

func (f *hostsFake) LowestWeek(context.Context, []string, time.Time) (map[string][]*int, error) {
	return f.lowest, nil
}

func (f *hostsFake) Tool(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
	if f.tool != nil {
		return f.tool(ctx, cluster, name, args)
	}
	switch {
	case cluster == "stg":
		return "Error: connection refused", nil
	case name == "k8s_list_nodes":
		return `[{"name":"node-a","status":"True","roles":["control-plane"]},{"name":"node-b","status":"True"}]`, nil
	case name == "k8s_node_pods":
		return `{"podsTotal":4,"allocatable":{"memory":"1000Mi"},"usage":{"podsWorkingSet":"300Mi"}}`, nil
	}
	return `{"spec":{"holderIdentity":"node-a_x"}}`, nil
}

func (f *hostsFake) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hostReads
}

func ptr[T any](v T) *T { return &v }

const miB = 1048576

// hostRow is a host with a snapshot, the way the vm-agent keeps one.
func hostRow(name string, cluster *string) vm.VMHostRow {
	age := 20
	return vm.VMHostRow{HostPlace: vm.HostPlace{Cluster: cluster}, Name: name, Units: []string{"nginx.service"}, Version: ptr("4"), LastSeenSeconds: 5, SnapshotAgeSeconds: &age,
		Snapshot: map[string]any{"memory": map[string]any{"totalBytes": 2000.0 * miB, "availableBytes": 800.0 * miB}}}
}

func newHostsRig(t *testing.T, src hosts.Source) *rig {
	t.Helper()
	return newRig(t, func(d *Deps) {
		d.Hosts, d.HostClusters = src, hosts.Clusters{Names: []string{"dev", "stg"}, Local: "dev"}
	})
}

func standardFake() *hostsFake {
	return &hostsFake{
		hosts: []vm.VMHostRow{hostRow("node-a", ptr("dev")), hostRow("vm-1", nil)},
		actions: []vm.VMActionRow{{ID: 9, Host: "vm-1", Unit: "nginx.service", Action: "restart", Status: "succeeded", CreatedAt: time.Unix(1_800_000_000, 0).UTC(), ExitCode: ptr(0)},
			{ID: 8, Host: "node-b", Unit: "kubelet.service", Action: "restart", Status: "failed", CreatedAt: time.Unix(1_799_999_000, 0).UTC()}},
	}
}

func TestListHostsShape(t *testing.T) {
	fx := newHostsRig(t, standardFake())
	code, body := fx.get("/hosts")
	if code != 200 {
		t.Fatal(code, body)
	}
	var f gen.Fleet
	if err := json.Unmarshal([]byte(body), &f); err != nil {
		t.Fatal(err, body)
	}
	if len(f.Clusters) != 2 || f.Clusters[0].Name != "dev" || !f.Clusters[0].Reachable || f.Clusters[1].Name != "stg" || f.Clusters[1].Reachable {
		t.Fatalf("groups: %+v", f.Clusters)
	}
	if n := f.Clusters[1].Note; n == nil || !strings.HasPrefix(*n, "k8s_list_nodes: Error: connection refused") {
		t.Errorf("stg note: %v", n)
	}
	dev := f.Clusters[0]
	if len(dev.Cards) != 2 || dev.Cards[0].Name != "node-b" || dev.Cards[1].Id != "node-a" {
		t.Errorf("dev cards: %+v", dev.Cards) // node-b has a flag (no agent reports there), so it sorts first
	}
	if len(dev.Holders) != 3 || dev.Holders[0].Node != "node-a" {
		t.Errorf("holders: %+v", dev.Holders)
	}
	a := dev.Cards[1]
	if !a.ControlPlane || a.K8s == nil || a.Pods == nil || a.Pods.HeadroomMi != 700 || a.Pods.Tone != gen.ToneOk || a.Host == nil || a.Host.AvailableMi != 800 || a.Agent == nil || len(a.Holds) != 3 {
		t.Errorf("node-a: %+v", a)
	}
	if len(f.Standalone) != 1 || f.Standalone[0].LastAction == nil || f.Standalone[0].LastAction.Id != 9 || f.Standalone[0].LastAction.FinishedAt != nil {
		t.Errorf("standalone: %+v", f.Standalone)
	}
	if len(f.Actions) != 2 || f.Summary.Hosts != 3 || f.Summary.Clusters != 2 || f.Summary.Standalone != 1 || f.Summary.Unreachable[0] != "stg" {
		t.Errorf("summary: %+v", f.Summary)
	}
	if len(f.Unread) == 0 || !strings.HasPrefix(f.Unread[0], "stg: k8s_list_nodes: Error: connection refused") {
		t.Errorf("unavailable: %q", f.Unread)
	}
	for _, want := range []string{`"k8s":null`, `"budget":null`, `"last_action":null`, `"roles":[]`, `"flags":[`, `"holders":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing from %s", want, body)
		}
	}
}

func TestHostsModelIsReadOncePer15Seconds(t *testing.T) {
	src := standardFake()
	fx := newHostsRig(t, src)
	for _, p := range []string{"/hosts", "/clusters/dev/hosts", "/hosts/vm-1", "/hosts"} {
		if c, b := fx.get(p); c != 200 {
			t.Fatal(p, c, b)
		}
	}
	if src.reads() != 1 {
		t.Fatalf("%d reads for four requests", src.reads())
	}
	fx.now = fx.now.Add(14 * time.Second)
	fx.get("/hosts")
	if src.reads() != 1 {
		t.Errorf("a read within 15 s: %d", src.reads())
	}
	fx.now = fx.now.Add(2 * time.Second)
	fx.get("/hosts")
	if src.reads() != 2 {
		t.Errorf("a read after 15 s: %d", src.reads())
	}
}

func TestListClusterHosts(t *testing.T) {
	src := standardFake()
	fx := newHostsRig(t, src)
	code, body := fx.get("/clusters/dev/hosts")
	if code != 200 {
		t.Fatal(code, body)
	}
	var r struct {
		Group   gen.HostGroup
		Actions []gen.HostAction
		Unread  []string
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	if r.Group.Name != "dev" || len(r.Group.Cards) != 2 {
		t.Errorf("group %+v", r.Group)
	}
	if len(r.Actions) != 1 || r.Actions[0].Id != 8 { // only the actions on this cluster's hosts: node-b's
		t.Errorf("actions %+v", r.Actions)
	}
	if len(r.Unread) == 0 {
		t.Error("the other cluster's trouble is still said")
	}
}

func TestInvalidNamesAreNotFoundWithoutARead(t *testing.T) {
	src := standardFake()
	fx := newHostsRig(t, src)
	for _, p := range []string{"/clusters/Dev/hosts", "/clusters/-x/hosts", "/hosts/" + strings.Repeat("a", 64), "/hosts/A", "/hosts/a_b", "/hosts/%2e%2e", "/hosts/a%00b"} {
		if c, b := fx.get(p); c != 404 || !strings.Contains(b, `"not_found"`) {
			t.Errorf("%s: %d %s", p, c, b)
		}
	}
	if src.reads() != 0 || len(src.histReads) != 0 {
		t.Errorf("read %d times, history %v", src.reads(), src.histReads)
	}
	for _, p := range []string{"/clusters/stg2/hosts", "/hosts/nobody"} {
		if c, b := fx.get(p); c != 404 || !strings.Contains(b, `"not_found"`) {
			t.Errorf("%s: %d %s", p, c, b)
		}
	}
}

func historyPoints(n int) []vm.StoredPoint {
	now := time.Unix(1_800_000_000, 0).UTC()
	var out []vm.StoredPoint
	for i := range n {
		avail := float64(500-i) * miB
		out = append(out, vm.StoredPoint{At: now.Add(-time.Duration(n-i) * 30 * time.Minute), Point: vm.HistoryPoint{MemAvailable: &avail}})
	}
	return out
}

func TestGetHostByIDAndByStandaloneName(t *testing.T) {
	src := standardFake()
	src.points = historyPoints(10)
	fx := newHostsRig(t, src)
	for _, id := range []string{"node-a", "vm-1"} {
		code, body := fx.get("/hosts/" + id)
		if code != 200 {
			t.Fatal(id, code, body)
		}
		var r struct {
			Host    gen.HostCard
			History *gen.HostHistory
			Actions []gen.HostAction
			Unread  []string
		}
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			t.Fatal(err)
		}
		if r.Host.Id != id || r.History == nil || len(r.History.Lowest) != 28 || r.Actions == nil {
			t.Errorf("%s: %+v", id, r)
		}
	}
	if got := strings.Join(src.histReads, ","); got != "node-a,vm-1" || src.reads() != 1 {
		t.Errorf("history reads %q, model reads %d: the history is read per request, the model once", got, src.reads())
	}
	_, body := fx.get("/hosts/vm-1")
	if !strings.Contains(body, `"id":9`) || strings.Contains(body, `"id":8`) {
		t.Errorf("a host's page lists its own actions: %s", body)
	}
	if len(src.histReads) != 3 {
		t.Errorf("history reads %v", src.histReads)
	}
}

func TestGetHostWithAHistoryThatCannotBeReadIsNullAndSaid(t *testing.T) {
	src := standardFake()
	src.historyErr = errors.New("connection to 10.1.2.3 refused")
	fx := newHostsRig(t, src)
	code, body := fx.get("/hosts/vm-1")
	if code != 200 || !strings.Contains(body, `"history":null`) || !strings.Contains(body, `"history: could not be read"`) || strings.Contains(body, "10.1.2.3") {
		t.Fatal(code, body)
	}
	if fx.logs.Len() == 0 || !strings.Contains(fx.logs.String(), "10.1.2.3") {
		t.Error("the cause belongs in the log")
	}
	// no points at all: a history, empty, not null
	src.historyErr, src.points = nil, nil
	if code, body = fx.get("/hosts/vm-1"); code != 200 || !strings.Contains(body, `"history":{"gaps":[],"lowest":[],"moved":[],"root_disk":null}`) {
		t.Fatal(code, body)
	}
}

func TestHostsAreForReadOnlyAndUp(t *testing.T) {
	fx := newHostsRig(t, standardFake())
	for _, p := range []string{"/hosts", "/hosts/vm-1", "/clusters/dev/hosts"} {
		if code, body := fx.getAs("read_only", p); code != 200 {
			t.Errorf("%s: %d %s", p, code, body)
		}
		if rec := fx.do(req{method: "GET", path: "/api/v1" + p}); rec.Code != 401 {
			t.Errorf("%s anonymous: %d", p, rec.Code)
		}
	}
}

// A request that waits for the model and runs out of its own budget is a 503; the load goes on for the next.
func TestHostsRequestPastItsBudgetIs503(t *testing.T) {
	src := standardFake()
	src.block = make(chan struct{})
	fx := newHostsRig(t, src)
	old := routeBudgets["listHosts"]
	routeBudgets["listHosts"] = 100 * time.Millisecond
	defer func() { routeBudgets["listHosts"] = old }()
	first := make(chan int, 1)
	go func() { c, _ := fx.get("/hosts"); first <- c }()
	deadline := time.Now().Add(5 * time.Second)
	for src.reads() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	code, body := fx.get("/hosts")
	if code != 503 || !strings.Contains(body, `"unavailable"`) {
		t.Errorf("%d %s", code, body)
	}
	close(src.block)
	if c := <-first; c != 200 {
		t.Errorf("the request that loaded: %d", c)
	}
}

// A host in a cluster is found by its id only: two clusters can each have a worker1, so a node name alone is
// no way to name one of them. A standalone host is found by its name too.
func TestGetHostByNodeNameFindsNoClusterHost(t *testing.T) {
	src := standardFake()
	src.hosts = append(src.hosts, hostRow("stg.worker1", ptr("stg")))
	src.hosts[len(src.hosts)-1].Node = ptr("worker1")
	fx := newHostsRig(t, src)
	if code, body := fx.get("/hosts/stg.worker1"); code != 200 || !strings.Contains(body, `"name":"worker1"`) {
		t.Fatal(code, body)
	}
	if code, body := fx.get("/hosts/worker1"); code != 404 {
		t.Errorf("%d %s", code, body)
	}
}

func TestHostCardsCarryTheirWeekOfLowestMemory(t *testing.T) {
	src := standardFake()
	week := make([]*int, 28)
	week[27] = ptr(512)
	src.lowest = map[string][]*int{"node-a": week}
	fx := newHostsRig(t, src)
	_, body := fx.get("/hosts")
	var f gen.Fleet
	if err := json.Unmarshal([]byte(body), &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range append(f.Clusters[0].Cards, f.Standalone...) {
		switch c.Id {
		case "node-a":
			if len(c.Lowest7d) != 28 || c.Lowest7d[0] != nil || *c.Lowest7d[27] != 512 {
				t.Errorf("node-a: %v", c.Lowest7d)
			}
		default:
			if c.Lowest7d == nil || len(c.Lowest7d) != 0 {
				t.Errorf("%s: %v", c.Id, c.Lowest7d)
			}
		}
	}
	if !strings.Contains(body, `"lowest_7d":[]`) {
		t.Errorf("a host with no points says [] and not null: %s", body)
	}
}
