package capacity

import (
	"context"
	"encoding/json"
	"math"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/contracts/tools"
	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/prometheus"
)

// The other half of the capacity question: not "who is unused" but "who is sized wrong". The one
// tool that joins two upstreams (declared requests/limits from the API server, observed usage from
// Prometheus) and does the join HERE rather than leaving it to the model: three model-written calls
// are three chances to be confidently wrong about a number that ends up in an RCA.

var (
	nsRe     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	windowRe = regexp.MustCompile(`^\d+[mhd]$`) // also the guard that keeps caller input out of the PromQL
)

// result is the tool's answer: {window, ...built, method}. Key order is the TypeScript literal's.
type result struct {
	Window string `json:"window"`
	tools.Rightsizing
	Method string `json:"method"`
}

// noMatch is the answer when no workload container matched the scope.
type noMatch struct {
	Window          string                 `json:"window"`
	Scanned         tools.Scanned          `json:"scanned"`
	Recommendations []tools.Recommendation `json:"recommendations"`
	Note            string                 `json:"note"`
}

type workloadObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Replicas *int `json:"replicas"`
		Template struct {
			Spec struct {
				Containers []oomContainer `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		DesiredNumberScheduled *int `json:"desiredNumberScheduled"`
	} `json:"status"`
}

type scope struct{ namespace, workload string }

func (s scope) has(ns, name string) bool {
	if ns == "" {
		return false
	}
	if s.namespace != "" {
		if ns != s.namespace {
			return false
		}
	} else if strings.HasPrefix(ns, "kube-") {
		return false
	}
	return s.workload == "" || name == s.workload
}

func recommendTool(c *k8s.Clients, prom *prometheus.Client) mcpserver.Tool {
	return mcpserver.Def("k8s_recommend_resources", func(ctx context.Context, a mcpserver.Args) (any, error) {
		ns, err := k8s.Optional(a, "namespace", nsRe)
		if err != nil {
			return nil, err
		}
		w, err := k8s.Optional(a, "workload", nsRe)
		if err != nil {
			return nil, err
		}
		window, err := k8s.Pattern(a, "window", windowRe, "24h")
		if err != nil {
			return nil, err
		}
		// Prometheus is the label on every failure here, the API server's included.
		out, err := recommend(ctx, c, prom, scope{ns, w}, window)
		return out, mcpserver.WithUpstream("prometheus", "Failed to build resource recommendations", err)
	})
}

func recommend(ctx context.Context, c *k8s.Clients, prom *prometheus.Client, sc scope, window string) (any, error) {
	if err := c.Ready(); err != nil {
		return nil, err
	}
	containers, err := collectContainers(ctx, c, sc)
	if err != nil {
		return nil, err
	}
	if len(containers) == 0 {
		return noMatch{Window: window, Recommendations: []tools.Recommendation{}, Note: noMatchNote(sc)}, nil
	}
	// `container!="POD"` drops the pause container, `container!=""` the pod-level rollup: both would
	// otherwise land in the join as a phantom container and skew the peak.
	sel := []string{`container!=""`, `container!="POD"`}
	if sc.namespace != "" {
		sel = append(sel, `namespace="`+sc.namespace+`"`)
	}
	m, err := readMetrics(ctx, prom, usageQueries(strings.Join(sel, ","), window))
	if err != nil {
		return nil, err
	}
	sized := markOomKilled(containers, killedPods(ctx, c, sc.namespace))
	hours := windowHours(window)
	built := buildRecommendations(sized, aggregateUsage(sized, m), hours)
	return result{Window: window, Rightsizing: built, Method: method(window, hours, built.Scanned.WithMetrics)}, nil
}

func noMatchNote(sc scope) string {
	n := "No Deployment/StatefulSet/DaemonSet container matched"
	if sc.namespace != "" {
		n += ` namespace "` + sc.namespace + `"`
	}
	if sc.workload != "" {
		n += ` workload "` + sc.workload + `"`
	}
	return n + "."
}

func collectContainers(ctx context.Context, c *k8s.Clients, sc scope) ([]workloadContainer, error) {
	var deploys, sets, daemons listed[workloadObj]
	err := parallel(
		func() (err error) {
			deploys, err = listAll[workloadObj](ctx, c.Kube, "/apis/apps/v1/deployments", nil)
			return
		},
		func() (err error) {
			sets, err = listAll[workloadObj](ctx, c.Kube, "/apis/apps/v1/statefulsets", nil)
			return
		},
		func() (err error) {
			daemons, err = listAll[workloadObj](ctx, c.Kube, "/apis/apps/v1/daemonsets", nil)
			return
		},
	)
	if err != nil {
		return nil, err
	}
	var out []workloadContainer
	collect := func(items []workloadObj, kind string, replicas func(workloadObj) *int) {
		for _, i := range items {
			if !sc.has(i.Metadata.Namespace, i.Metadata.Name) {
				continue
			}
			for _, ct := range i.Spec.Template.Spec.Containers {
				if ct.Name == "" {
					continue
				}
				r := 0
				if p := replicas(i); p != nil {
					r = *p
				}
				out = append(out, workloadContainer{Kind: kind, Namespace: i.Metadata.Namespace, Workload: i.Metadata.Name,
					Container: ct.Name, Replicas: r,
					CPURequest: parseCPU(ct.Resources.Requests["cpu"]), MemRequest: parseMem(ct.Resources.Requests["memory"]),
					CPULimit: parseCPU(ct.Resources.Limits["cpu"]), MemLimit: parseMem(ct.Resources.Limits["memory"])})
			}
		}
	}
	collect(deploys.items, "Deployment", func(w workloadObj) *int { return w.Spec.Replicas })
	collect(sets.items, "StatefulSet", func(w workloadObj) *int { return w.Spec.Replicas })
	collect(daemons.items, "DaemonSet", func(w workloadObj) *int { return w.Status.DesiredNumberScheduled })
	return out, nil
}

// killedPods lists the pods whose containers the kernel killed at their limit. A failed listing
// marks nothing: the recommendation is then today's, never an error.
func killedPods(ctx context.Context, c *k8s.Clients, namespace string) []oomPod {
	path := "/api/v1/pods"
	if namespace != "" {
		path = "/api/v1/namespaces/" + namespace + "/pods"
	}
	pods, err := listAll[oomPod](ctx, c.Kube, path, nil)
	if err != nil {
		return nil
	}
	return pods.items
}

// readMetrics runs the three usage queries at once: one instant query for the whole scope rather
// than one per workload, which is what keeps the p95 subquery affordable.
func readMetrics(ctx context.Context, prom *prometheus.Client, q queries) (metrics, error) {
	var m metrics
	err := parallel(
		func() (err error) { m.cpu, err = vector(ctx, prom, q.cpu); return },
		func() (err error) { m.mem, err = vector(ctx, prom, q.mem); return },
		func() (err error) { m.throttle, err = vector(ctx, prom, q.throttle); return },
	)
	return m, err
}

// vector is an instant query as "namespace/pod/container" -> value; a series missing a label or a
// finite number is dropped.
func vector(ctx context.Context, prom *prometheus.Client, promql string) (seriesSet, error) {
	body, err := prom.Query(ctx, promql, "")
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
	_ = json.Unmarshal(body, &res) // `res.data?.data?.result ?? []`: a body without a result is an empty vector
	out := seriesSet{}
	for _, s := range res.Data.Result {
		ns, pod, ct := s.Metric["namespace"], s.Metric["pod"], s.Metric["container"]
		if ns == "" || pod == "" || ct == "" || len(s.Value) < 2 {
			continue
		}
		if v := mcpserver.JSNumber(s.Value[1]); !math.IsNaN(v) && !math.IsInf(v, 0) {
			out[ns+"/"+pod+"/"+ct] = v
		}
	}
	return out, nil
}

func method(window string, hours float64, withMetrics int) string {
	s := "CPU request = p95 of a 5m rate over " + window + ", x1.15. Memory request = peak working set x1.2, " +
		"memory limit = peak x1.5. Per container, taking the busiest replica. " +
		"A container flagged `oom_killed` is the exception: its peak is capped by the limit that killed it, so " +
		"its memory limit is the CURRENT limit raised by the larger of x1.2 and +" + fmtMem(oomMinBumpBytes) + ", " +
		"never less — see its `observed.memoryNote`. " +
		"This is a percentile heuristic, NOT VPA: it has no seasonality model, so a workload whose real peak " +
		"falls outside " + window + " will be sized too small — widen `window` before acting on a surprisingly low number. " +
		"A CPU limit is only ever raised, never introduced." +
		" `idleWorkloads` lists workloads whose every measured container stayed under " + num(idleCPUCores*1000) + "m " +
		"CPU for the whole window — the candidates for a reversible scale-to-zero quarantine. It is a claim " +
		"about THIS WINDOW and nothing else: a workload that bursts on a schedule longer than " + window + " looks " +
		"identical to one that does nothing."
	if hours < idleMinWindowHours {
		s += " No workload was assessed for idleness: `window` is " + window + " and idleness needs at least " +
			num(idleMinWindowHours) + "h, because an hour of quiet is not evidence of anything. Re-run with `window: \"24h\"`."
	}
	if withMetrics == 0 {
		s += " WARNING: not one container had metrics — cadvisor (container_cpu_usage_seconds_total) is probably not being scraped, so every number here is absent, not zero."
	}
	return s
}
