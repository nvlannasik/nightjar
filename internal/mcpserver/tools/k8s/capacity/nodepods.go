package capacity

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"slices"

	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/prometheus"
)

// "What runs on this node, and what is using it": the first question of every node incident.
// The pod list is the API server's; the usage is Prometheus' and best-effort: a failed query leaves
// its fields null and says so in `usage.unavailable`, never an error and never a zero. Every pod on
// the node, not only the busy ones: QoS decides who the kubelet evicts first, and a BestEffort pod
// using nothing is still the first victim.

var nodeRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

func nodePodsTool(c *k8s.Clients, prom *prometheus.Client) mcpserver.Tool {
	label := func(a mcpserver.Args) string { return "Failed to read node " + a.Str("name") }
	return k8s.DefL(c, "k8s_node_pods", label, func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		name := a.Str("name")
		if !nodeRe.MatchString(name) {
			return nil, &mcpserver.ValidationError{Msg: "name: a node name"}
		}
		raw, err := getRaw(ctx, kc, "/api/v1/nodes/"+name, nil)
		if err != nil {
			return nil, err
		}
		var node struct {
			Status struct {
				Allocatable map[string]string `json:"allocatable"`
			} `json:"status"`
		}
		if err := json.Unmarshal(raw, &node); err != nil {
			return nil, err
		}
		pods, err := listAll[podLike](ctx, kc, "/api/v1/pods", url.Values{"fieldSelector": {"spec.nodeName=" + name}})
		if err != nil {
			return nil, err
		}
		out := buildNodePods(nodeInfo{name: name, allocatable: node.Status.Allocatable}, pods.items, readNodeUsage(ctx, prom, name))
		if !pods.complete {
			out.Incomplete = "the pod listing hit its ceiling — the list is partial"
		}
		return out, nil
	})
}

// scalar is the first sample of an instant query; nil when there is none or it is not finite.
func scalar(ctx context.Context, prom *prometheus.Client, promql string) (*float64, error) {
	body, err := prom.Query(ctx, promql, "")
	if err != nil {
		return nil, err
	}
	var res struct {
		Data struct {
			Result []struct {
				Value []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &res)
	if len(res.Data.Result) == 0 || len(res.Data.Result[0].Value) < 2 {
		return nil, nil
	}
	if v := mcpserver.JSNumber(res.Data.Result[0].Value[1]); !math.IsNaN(v) && !math.IsInf(v, 0) {
		return &v, nil
	}
	return nil, nil
}

// podWorkingSet is "namespace/pod" -> bytes, max by container first: cAdvisor is scraped twice on
// some clusters (see usageQueries).
func podWorkingSet(ctx context.Context, prom *prometheus.Client, node string) (map[string]float64, error) {
	q := `sum by (namespace, pod) (max by (namespace, pod, container) (container_memory_working_set_bytes{node="` + node + `",container!="",container!="POD"}))`
	body, err := prom.Query(ctx, q, "")
	if err != nil {
		return nil, err
	}
	var res struct {
		Data struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &res)
	out := map[string]float64{}
	for _, s := range res.Data.Result {
		if s.Metric["namespace"] == "" || s.Metric["pod"] == "" || len(s.Value) < 2 {
			continue
		}
		if v := mcpserver.JSNumber(s.Value[1]); !math.IsNaN(v) && !math.IsInf(v, 0) {
			out[s.Metric["namespace"]+"/"+s.Metric["pod"]] = v
		}
	}
	return out, nil
}

// readNodeUsage asks node-exporter, keyed by instance, through node_uname_info for the node's name.
func readNodeUsage(ctx context.Context, prom *prometheus.Client, name string) nodeUsage {
	byName := func(metric, extra string) string {
		return "max(" + metric + extra + " * on(instance) group_left(nodename) node_uname_info{nodename=\"" + name + "\"})"
	}
	var u nodeUsage
	targets := []struct {
		label string
		query string
		dst   **float64
	}{
		{"memoryAvailable", byName("node_memory_MemAvailable_bytes", ""), &u.memoryAvailable},
		{"memoryTotal", byName("node_memory_MemTotal_bytes", ""), &u.memoryTotal},
		{"rootFsAvailable", byName("node_filesystem_avail_bytes", `{mountpoint="/"}`), &u.rootFsAvailable},
		{"rootFsSize", byName("node_filesystem_size_bytes", `{mountpoint="/"}`), &u.rootFsSize},
	}
	failed := make([]bool, len(targets)+1)
	fns := make([]func() error, 0, len(targets)+1)
	for i, t := range targets {
		fns = append(fns, func() (err error) {
			*t.dst, err = scalar(ctx, prom, t.query)
			failed[i] = err != nil
			return nil
		})
	}
	fns = append(fns, func() (err error) {
		u.podWorkingSet, err = podWorkingSet(ctx, prom, name)
		failed[len(targets)] = err != nil
		return nil
	})
	_ = parallel(fns...)
	for i, t := range targets {
		if failed[i] {
			u.unavailable = append(u.unavailable, t.label)
		}
	}
	if failed[len(targets)] {
		u.unavailable = append(u.unavailable, "podWorkingSet")
		u.podWorkingSet = map[string]float64{}
	}
	if u.memoryTotal == nil && !slices.Contains(u.unavailable, "memoryTotal") {
		u.unavailable = append(u.unavailable, "node-exporter has no series for this node")
	}
	return u
}
