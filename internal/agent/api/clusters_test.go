package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
)

// toolFake answers k8s_cluster_inventory per cluster and counts what it was asked.
type toolFake struct {
	hostsFake
	mu    sync.Mutex
	calls []string
	args  []map[string]any
	reply map[string]string // by cluster; "" is the default
	err   map[string]error
	hang  bool
}

func (f *toolFake) Tool(ctx context.Context, cluster, name string, args map[string]any) (string, error) {
	f.mu.Lock()
	f.calls, f.args = append(f.calls, cluster+"/"+name), append(f.args, args)
	hang := f.hang
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if e, ok := f.err[cluster]; ok {
		return "", e
	}
	if e, ok := f.err[""]; ok {
		return "", e
	}
	if r, ok := f.reply[cluster]; ok {
		return r, nil
	}
	return f.reply[""], nil
}

func (f *toolFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

const goldenDir = "../../mcpserver/tools/k8s/inspect/testdata/"

// golden is what the real k8s_cluster_inventory tool answers to {detail: true}, from the mcp-server's own
// test data: if the tool's output changes, this page's decoder sees it here.
func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(goldenDir + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func newClustersRig(t *testing.T, f *toolFake, opts ...func(*Deps)) *rig {
	t.Helper()
	return newRig(t, append([]func(*Deps){func(d *Deps) {
		d.Hosts, d.HostClusters = f, hosts.Clusters{Names: []string{"dev", "stg"}, Local: "dev"}
	}}, opts...)...)
}

func okFake() *toolFake {
	b, err := os.ReadFile(goldenDir + "inventory_detail.expected.json")
	if err != nil {
		panic(err)
	}
	return &toolFake{reply: map[string]string{"": strings.TrimSpace(string(b))}}
}

func decodeStrict[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%v\n%s", err, body)
	}
	return v
}

// sameJSON fails unless a body and the generated type's own marshalling are the same document: every
// field of the contract present with its name and type, and none beside it.
func sameJSON[T any](t *testing.T, body string) T {
	t.Helper()
	v := decodeStrict[T](t, body)
	again, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var a, b bytes.Buffer
	if err := json.Compact(&a, []byte(body)); err != nil {
		t.Fatal(err)
	}
	var x, y any
	_ = json.Unmarshal(a.Bytes(), &x)
	_ = json.Unmarshal(again, &y)
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	b.Write(yb)
	if !bytes.Equal(xb, b.Bytes()) {
		t.Fatalf("the contract's type does not round-trip the body:\n got: %s\nwant: %s", xb, yb)
	}
	return v
}

func TestListClustersOfARegistry(t *testing.T) {
	fx := newClustersRig(t, okFake())
	code, body := fx.get("/clusters")
	if code != 200 || strings.TrimSpace(body) != `{"items":[{"local":true,"name":"dev"},{"local":false,"name":"stg"}]}` {
		t.Fatal(code, body)
	}
}

// E3: an agent without a registry has one cluster, named local.
func TestListClustersWithoutARegistryIsLocal(t *testing.T) {
	fx := newRig(t, func(d *Deps) { d.Hosts = okFake() })
	if code, body := fx.get("/clusters"); code != 200 || strings.TrimSpace(body) != `{"items":[{"local":true,"name":"local"}]}` {
		t.Fatal(code, body)
	}
	if code, _ := fx.get("/clusters/local/inventory"); code != 200 {
		t.Errorf("local: %d", code)
	}
	if code, _ := fx.get("/clusters/dev/inventory"); code != 404 {
		t.Errorf("a registry name without a registry: %d", code)
	}
}

func TestInventoryDecodesTheMcpServersOwnAnswer(t *testing.T) {
	f := okFake()
	fx := newClustersRig(t, f)
	code, body := fx.get("/clusters/dev/inventory")
	if code != 200 {
		t.Fatal(code, body)
	}
	if f.calls[0] != "dev/k8s_cluster_inventory" || f.args[0]["detail"] != true || len(f.args[0]) != 1 {
		t.Errorf("read %v %v", f.calls, f.args)
	}
	inv := sameJSON[gen.Inventory](t, body)
	if len(inv.Namespaces) != 7 {
		t.Fatalf("%d namespaces", len(inv.Namespaces))
	}
	var sample, empty, kube int = -1, -1, -1
	for i, n := range inv.Namespaces {
		switch n.Name {
		case "sample-apps":
			sample = i
		case "empty":
			empty = i
		case "kube-system":
			kube = i
		}
	}
	ns := inv.Namespaces[sample]
	if len(ns.Workloads) != 3 || ns.Workloads[0].Name != "orders-api" {
		t.Fatalf("workloads: %+v", ns.Workloads)
	}
	orders, front, cron := ns.Workloads[0], ns.Workloads[1], ns.Workloads[2]
	if orders.ManagedBy.Type != "helmrelease" || *orders.ManagedBy.Name != "orders-api" || *orders.ManagedBy.Namespace != "flux-app" || *orders.ManagedBy.Chart != "orders-api-0.4.0" || orders.ManagedBy.Path != nil {
		t.Errorf("helmrelease: %+v", orders.ManagedBy)
	}
	if *orders.Ready != 1 || *orders.Desired != 2 || len(orders.Images) != 2 || orders.Schedule != nil {
		t.Errorf("orders: %+v", orders)
	}
	if front.ManagedBy.Type != "helm" || front.ManagedBy.Name != nil || *front.ManagedBy.Chart != "storefront-0.3.1" {
		t.Errorf("helm: %+v", front.ManagedBy)
	}
	if cron.Ready != nil || cron.Desired != nil || *cron.Schedule != "0 2 * * *" {
		t.Errorf("cronjob: %+v", cron)
	}
	if s := ns.Services[0]; s.Name != "orders-api" || s.Type != "ClusterIP" || len(s.Ports) != 3 || s.Ports[0] != "80/TCP→8080" || s.Serves[0] != "orders-api" {
		t.Errorf("service: %+v", s)
	}
	if g := ns.Ingresses[0]; g.Name != "storefront" || g.Hosts[0] != "shop.example.com" || len(g.Backends) != 4 {
		t.Errorf("ingress: %+v", g)
	}
	// a list is [], never null
	e := inv.Namespaces[empty]
	if e.Workloads == nil || e.Services == nil || e.Ingresses == nil || e.System || !inv.Namespaces[kube].System {
		t.Errorf("empty: %+v", e)
	}
	if !strings.Contains(body, `"workloads":[]`) || strings.Contains(body, "null,") && strings.Contains(body, `"images":null`) {
		t.Error("a null list in the body")
	}
	if !inv.Scanned.Complete || inv.Scanned.Namespaces != 7 {
		t.Errorf("scanned: %+v", inv.Scanned)
	}
}

// Every inventory the mcp-server's tests pin decodes, in both shapes it has (detail and a namespace).
func TestEveryGoldenInventoryDecodes(t *testing.T) {
	for _, name := range []string{"inventory_detail", "inventory_namespace", "inventory_flux_refused", "inventory_configmap_refused", "inventory_configmap_missing", "inventory_paged_namespaces"} {
		inv, err := parseInventory(golden(t, name+".expected.json"))
		if err != nil || len(inv.Namespaces) == 0 {
			t.Errorf("%s: %v %+v", name, err, inv)
		}
	}
}

func TestInventoryIsKeptForAMinuteAndAFailureIsNot(t *testing.T) {
	f := okFake()
	fx := newClustersRig(t, f)
	for range 3 {
		if code, body := fx.get("/clusters/dev/inventory"); code != 200 {
			t.Fatal(code, body)
		}
	}
	if f.count() != 1 {
		t.Errorf("%d reads for three requests", f.count())
	}
	fx.get("/clusters/stg/inventory")
	if f.count() != 2 {
		t.Errorf("another cluster has its own entry: %d", f.count())
	}
	fx.now = fx.now.Add(61 * time.Second)
	fx.get("/clusters/dev/inventory")
	if f.count() != 3 {
		t.Errorf("a stale entry is read again: %d", f.count())
	}

	bad := &toolFake{reply: map[string]string{"": "Error: Failed to read the cluster inventory: forbidden"}}
	fx = newClustersRig(t, bad)
	for range 2 {
		fx.get("/clusters/dev/inventory")
	}
	if bad.count() != 2 {
		t.Errorf("a failure was kept: %d reads", bad.count())
	}
}

func TestAnInventoryThatCannotBeReadIs503WithTheReason(t *testing.T) {
	for name, f := range map[string]*toolFake{
		"error text":       {reply: map[string]string{"": "Error: Failed to read the cluster inventory: deployments.apps is forbidden"}},
		"not json":         {reply: map[string]string{"": "<html>bad gateway</html>"}},
		"not an inventory": {reply: map[string]string{"": `{"namespaces":[]}`}},
		"empty":            {reply: map[string]string{"": ""}},
		"transport":        {err: map[string]error{"": errors.New("mcp not connected")}},
	} {
		fx := newClustersRig(t, f)
		code, body := fx.get("/clusters/dev/inventory")
		e := decodeStrict[gen.Error](t, body)
		if code != 503 || e.Error.Code != "cluster_unreachable" || e.Error.Message == "" {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	f := &toolFake{reply: map[string]string{"": "Error: Failed to read the cluster inventory: deployments.apps is forbidden"}}
	_, body := newClustersRig(t, f).get("/clusters/dev/inventory")
	if !strings.Contains(body, "deployments.apps is forbidden") {
		t.Errorf("the reason is not in %s", body)
	}
}

// A named cluster that cannot be reached is an error, never the local cluster's answer.
func TestAClusterThatIsDownIsNotAnsweredWithAnother(t *testing.T) {
	f := &toolFake{reply: map[string]string{"": golden(t, "inventory_detail.expected.json"), "stg": "Error: connection refused"}}
	fx := newClustersRig(t, f)
	if code, _ := fx.get("/clusters/dev/inventory"); code != 200 {
		t.Fatal(code)
	}
	code, body := fx.get("/clusters/stg/inventory")
	if code != 503 || !strings.Contains(body, "cluster_unreachable") || !strings.Contains(body, "connection refused") {
		t.Errorf("%d %s", code, body)
	}
	if f.calls[len(f.calls)-1] != "stg/k8s_cluster_inventory" {
		t.Errorf("%v", f.calls)
	}
}

func TestNoAnswerInTimeIs503(t *testing.T) {
	old := inventoryWait
	inventoryWait = 50 * time.Millisecond
	defer func() { inventoryWait = old }()
	f := &toolFake{hang: true}
	code, body := newClustersRig(t, f).get("/clusters/stg/inventory")
	if code != 503 || !strings.Contains(body, "cluster_unreachable") || !strings.Contains(body, "stg did not answer") {
		t.Errorf("%d %s", code, body)
	}
}

func TestAnUnknownOrMalformedClusterIs404BeforeAnyRead(t *testing.T) {
	f := okFake()
	fx := newClustersRig(t, f)
	for _, p := range []string{"/clusters/prd/inventory", "/clusters/Dev/inventory", "/clusters/prd/model", "/clusters/..%2Fx/model", "/clusters/%00/inventory"} {
		if code, body := fx.get(p); code != 404 {
			t.Errorf("%s: %d %s", p, code, body)
		}
	}
	if f.count() != 0 {
		t.Errorf("%d reads", f.count())
	}
}

func TestAnInventoryThatDoesNotAnswerLeavesAWarningWithTheRedactedCause(t *testing.T) {
	old := inventoryWait
	inventoryWait = 50 * time.Millisecond
	defer func() { inventoryWait = old }()
	for name, f := range map[string]*toolFake{
		"timeout": {hang: true},
		"empty":   {reply: map[string]string{"": "  "}},
		"tool":    {reply: map[string]string{"": `Error: Get "http://k.test/api?token=LOGSECRET": refused`}},
	} {
		fx := newClustersRig(t, f)
		if code, _ := fx.get("/clusters/stg/inventory"); code != 503 {
			t.Fatalf("%s: %d", name, code)
		}
		logs := fx.logs.String()
		if !strings.Contains(logs, `"level":"WARN"`) || !strings.Contains(logs, `"cluster":"stg"`) || strings.Contains(logs, "LOGSECRET") {
			t.Errorf("%s: %s", name, logs)
		}
	}
}
