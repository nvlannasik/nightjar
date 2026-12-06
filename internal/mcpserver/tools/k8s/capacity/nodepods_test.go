package capacity

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/prometheus"

	"github.com/nvlannasik/nightjar/pkg/response"
)

func node() nodeInfo {
	return nodeInfo{name: "worker3-vm", allocatable: map[string]string{"cpu": "2", "memory": "1900Mi"}}
}

type podOpt struct {
	qos, req, lim, cpu, phase string
	restarts                  int
}

func pod(ns, name string, o podOpt) podLike {
	p := podLike{}
	p.Metadata.Namespace, p.Metadata.Name = ns, name
	res := resources{Requests: map[string]string{}, Limits: map[string]string{}}
	if o.req != "" {
		res.Requests["memory"] = o.req
	}
	if o.cpu != "" {
		res.Requests["cpu"] = o.cpu
	}
	if o.lim != "" {
		res.Limits["memory"] = o.lim
	}
	p.Spec.Containers = []podContainer{{Resources: res}}
	p.Status.Phase, p.Status.QOSClass = "Running", "Burstable"
	if o.phase != "" {
		p.Status.Phase = o.phase
	}
	if o.qos != "" {
		p.Status.QOSClass = o.qos
	}
	p.Status.ContainerStatuses = []containerStatus{{Ready: true, RestartCount: o.restarts}}
	return p
}

func evicted(name, at, msg string) podLike {
	p := podLike{}
	p.Metadata.Namespace, p.Metadata.Name = "monitoring", name
	p.Status.Phase, p.Status.Reason, p.Status.QOSClass, p.Status.Message = "Failed", "Evicted", "BestEffort", msg
	p.Status.Conditions = []podCondition{{Type: "DisruptionTarget", LastTransitionTime: at}}
	return p
}

func podNames(rows []podRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Pod)
	}
	return out
}

func TestPodsAreOrderedByLiveWorkingSetAndTheHogIsNamedEvenWhenItsRequestIsSmall(t *testing.T) {
	out := buildNodePods(node(), []podLike{
		pod("kube-system", "calico-node-x", podOpt{req: "100Mi"}),
		pod("bench", "hog-1", podOpt{req: "64Mi", lim: "512Mi"}),
		pod("app", "idle", podOpt{qos: "BestEffort"}),
	}, nodeUsage{memoryTotal: f(1968 * mib), memoryAvailable: f(800 * mib),
		podWorkingSet: map[string]float64{"kube-system/calico-node-x": 139 * mib, "bench/hog-1": 310 * mib}})
	if got := strings.Join(podNames(out.Pods), ","); got != "hog-1,calico-node-x,idle" {
		t.Fatal(got)
	}
	hog, idle := out.Pods[0], out.Pods[2]
	if *hog.MemoryWorkingSet != "310Mi" || hog.MemoryRequest != "64Mi" {
		t.Errorf("%+v", hog)
	}
	// BestEffort with no sample keeps its place: it is the first eviction victim
	if idle.QOS != "BestEffort" || idle.MemoryWorkingSet != nil || idle.MemoryLimit != "none" {
		t.Errorf("%+v", idle)
	}
	u := out.Usage
	if *u.MemoryUsedPct != 59.3 || *u.MemoryUsed != "1168Mi" || *u.PodsWorkingSet != "449Mi" || *u.PodsHeadroom != "1451Mi" {
		t.Errorf("%+v", u)
	}
}

func TestAllocatedIsWhatTheSchedulerPromisedAndFinishedPodsCountForNeither(t *testing.T) {
	out := buildNodePods(node(), []podLike{
		pod("a", "x", podOpt{req: "950Mi", cpu: "500m", lim: "1900Mi"}),
		pod("a", "done", podOpt{req: "900Mi", phase: "Succeeded"}),
	}, nodeUsage{})
	a := out.Allocated
	if out.PodsTotal != 1 || a.CPURequests != "500m" || *a.CPURequestsPct != 25 || a.MemoryRequests != "950Mi" || *a.MemoryRequestsPct != 50 || a.MemoryLimits != "1900Mi" || *a.MemoryLimitsPct != 100 {
		t.Errorf("%+v", a)
	}
}

func TestAFailedUsageReadIsNullAndNamedNeverZero(t *testing.T) {
	out := buildNodePods(node(), []podLike{pod("a", "x", podOpt{})}, nodeUsage{unavailable: []string{"memoryTotal", "podWorkingSet"}})
	u := out.Usage
	if u.MemoryTotal != nil || u.MemoryUsedPct != nil || u.MemoryUsed != nil || u.PodsWorkingSet != nil || u.PodsHeadroom != nil || out.Pods[0].MemoryWorkingSet != nil {
		t.Errorf("%+v", u)
	}
	if strings.Join(u.Unavailable, ",") != "memoryTotal,podWorkingSet" {
		t.Errorf("%v", u.Unavailable)
	}
}

// Production, 2026-11-14: master3-vm under MemoryPressure, and the RCA could not name the victims.
func TestEvictedPodsAreListedNewestFirstAndStayOutOfTheLivePodList(t *testing.T) {
	crashed := podLike{}
	crashed.Metadata.Namespace, crashed.Metadata.Name, crashed.Status.Phase, crashed.Status.Reason = "a", "crashed", "Failed", "Error"
	pods := []podLike{
		pod("kube-system", "kube-apiserver-master3-vm", podOpt{req: "250Mi"}),
		evicted("node-exporter-fnr5x", "2026-11-15T02:03:26Z", "The node was low on resource: memory. Container node-exporter was using 23356Ki, request is 0"),
		evicted("speaker-vt4p2", "2026-11-15T02:05:22Z", "The node was low on resource: memory. Container speaker was using 10860Ki, request is 0"),
		crashed,
	}
	out := buildNodePods(node(), pods, nodeUsage{})
	if got := strings.Join(podNames(out.Pods), ","); got != "kube-apiserver-master3-vm" {
		t.Errorf("live pods %s", got)
	}
	if len(out.Evicted) != 2 || out.Evicted[0].Pod != "speaker-vt4p2" || out.Evicted[1].Pod != "node-exporter-fnr5x" {
		t.Fatalf("%+v", out.Evicted)
	}
	if !strings.Contains(out.Evicted[0].Message, "low on resource: memory") || out.Evicted[0].QOS != "BestEffort" {
		t.Errorf("%+v", out.Evicted[0])
	}
	if got := evictedOf([]podLike{pod("a", "fine", podOpt{})}); got == nil || len(got) != 0 {
		t.Errorf("%#v", got)
	}
}

func TestEvictionTimesComeOutAsISOAndSortByInstant(t *testing.T) {
	// weekday-first text would sort "Wed" after "Sun": the instants say otherwise
	out := evictedOf([]podLike{evicted("earlier", "2026-11-11T00:00:00Z", "m"), evicted("later", "2026-11-15T00:00:00Z", "m")})
	if out[0].Pod != "later" || *out[0].At != "2026-11-15T00:00:00.000Z" || *out[1].At != "2026-11-11T00:00:00.000Z" {
		t.Errorf("%+v %+v", out[0], out[1])
	}
	bad := evictedOf([]podLike{evicted("x", "not a time", "m")})
	if bad[0].At != nil {
		t.Error("an unparseable time must be null")
	}
}

func TestToFixed1RoundsHalfUpOnTheExactValueLikeJS(t *testing.T) {
	for in, want := range map[float64]string{0.25: "0.3", 0.15: "0.1", 29.25: "29.3", 0.05: "0.1", 7.0: "7.0", 0: "0.0"} {
		if got := toFixed1(in); got != want {
			t.Errorf("toFixed1(%v) = %s, want %s", in, got, want)
		}
	}
}

func TestNodePodsKeyOrder(t *testing.T) {
	b, err := response.Marshal(buildNodePods(node(), nil, nodeUsage{}))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	at := -1
	for _, k := range []string{`"node":`, `"allocatable":`, `"allocated":`, `"usage":`, `"podsTotal":`, `"evicted":[]`, `"pods":[]`, `"note":`} {
		i := strings.Index(s, k)
		if i <= at {
			t.Fatalf("%s out of order in %s", k, s)
		}
		at = i
	}
}

func TestNodeQueriesAreTheTypeScriptOnes(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.Query().Get("query"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer srv.Close()
	readNodeUsage(context.Background(), prometheus.NewClient(mcpserver.Config{Prometheus: mcpserver.Upstream{URL: srv.URL}, UpstreamTimeout: time.Second}, nil), "worker1-raspi")
	sort.Strings(got)
	want := []string{
		`max(node_filesystem_avail_bytes{mountpoint="/"} * on(instance) group_left(nodename) node_uname_info{nodename="worker1-raspi"})`,
		`max(node_filesystem_size_bytes{mountpoint="/"} * on(instance) group_left(nodename) node_uname_info{nodename="worker1-raspi"})`,
		`max(node_memory_MemAvailable_bytes * on(instance) group_left(nodename) node_uname_info{nodename="worker1-raspi"})`,
		`max(node_memory_MemTotal_bytes * on(instance) group_left(nodename) node_uname_info{nodename="worker1-raspi"})`,
		`sum by (namespace, pod) (max by (namespace, pod, container) (container_memory_working_set_bytes{node="worker1-raspi",container!="",container!="POD"}))`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s", strings.Join(got, "\n"))
	}
}
