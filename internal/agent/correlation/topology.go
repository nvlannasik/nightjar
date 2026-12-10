package correlation

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

// Cross-group correlation by the LIVE call graph (TS agent/correlation/topology.ts). Edges come
// from traffic, never names: http_client_requests_total{service,peer} is the sample apps'
// client-metric contract. Fail open: no graph means no correlation.

const CallGraphQuery = "sum by (namespace, service, peer) (rate(http_client_requests_total[1h])) > 0"

const (
	windowMs  = 30 * 60_000
	cacheTTL  = 5 * time.Minute
	queryWait = 3 * time.Second
)

type Edge struct{ From, To string }

// CallGraph is the observed callers per namespace.
type CallGraph map[string][]Edge

// ParseCallGraph reads prometheus_query's answer: resultType/result at top level, or the
// status/data envelope. ok is false for anything but a vector (an empty vector is an empty graph).
func ParseCallGraph(raw string) (CallGraph, bool) {
	type series struct {
		Metric map[string]string `json:"metric"`
	}
	type vec struct {
		ResultType string   `json:"resultType"`
		Result     []series `json:"result"`
	}
	var top struct {
		vec
		Status string `json:"status"`
		Data   *vec   `json:"data"`
	}
	if json.Unmarshal([]byte(raw), &top) != nil {
		return nil, false
	}
	v := top.vec
	if v.ResultType != "vector" || v.Result == nil {
		if top.Status != "success" || top.Data == nil || top.Data.ResultType != "vector" || top.Data.Result == nil {
			return nil, false
		}
		v = *top.Data
	}
	g := CallGraph{}
	for _, s := range v.Result {
		ns, svc, peer := s.Metric["namespace"], s.Metric["service"], s.Metric["peer"]
		if ns == "" || svc == "" || peer == "" || svc == peer {
			continue
		}
		g[ns] = append(g[ns], Edge{svc, peer})
	}
	return g, true
}

// Graphs fetches and caches the call graph, one entry per cluster: dev's and stg's are different
// data. Zero value is not usable; use NewGraphs.
type Graphs struct {
	Tools   mcpclient.Tools
	Reg     cluster.Registry
	Now     func() time.Time
	Timeout time.Duration
	mu      sync.Mutex
	cache   map[string]cached
}

type cached struct {
	at    time.Time
	graph CallGraph
}

func NewGraphs(t mcpclient.Tools, reg cluster.Registry) *Graphs {
	return &Graphs{Tools: t, Reg: reg, Now: time.Now, Timeout: queryWait, cache: map[string]cached{}}
}

// ForAlert is the graph for an alert's own cluster. This runs before any investigation binds a
// cluster, so the alert's is bound here. An unlabelled alert in strict mode gets none and sends no
// query: an unscoped one would return the combined cross-cluster graph. Single-cluster mode binds nothing.
func (g *Graphs) ForAlert(ctx context.Context, labels map[string]string) (CallGraph, bool) {
	name, applies := cluster.AlertCluster(labels, g.Reg)
	if applies && name == "" {
		return nil, false
	}
	return g.ServiceGraph(ctx, name)
}

// ServiceGraph is the cluster's graph, cached 5 min; a failure is never cached and never an error.
func (g *Graphs) ServiceGraph(ctx context.Context, name string) (CallGraph, bool) {
	g.mu.Lock()
	c, hit := g.cache[name]
	g.mu.Unlock()
	if hit && g.Now().Sub(c.at) < cacheTTL {
		return c.graph, true
	}
	if name != "" {
		ctx = cluster.WithCluster(ctx, &name)
	}
	ctx, cancel := context.WithTimeout(ctx, g.Timeout)
	defer cancel()
	raw, err := g.Tools.CallTool(ctx, "prometheus_query", map[string]any{"query": CallGraphQuery})
	if err != nil {
		slog.Info("correlation: graph unavailable", "cluster", name, "err", err.Error())
		return nil, false
	}
	graph, ok := ParseCallGraph(raw)
	if !ok {
		slog.Info("correlation: graph unavailable: not a vector", "cluster", name, "answer", head(raw, 120))
		return nil, false
	}
	g.mu.Lock()
	g.cache[name] = cached{g.Now(), graph}
	g.mu.Unlock()
	return graph, true
}

func head(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// AlertRef is the alert looking for a parent.
type AlertRef struct {
	Namespace string
	Subjects  []string
	StartsAt  int64
}

// Via is why two groups are related: the same service, or one call edge.
type Via struct {
	SameService bool
	Edge        Edge
}

type Relation struct {
	Incident incidents.OpenIncident
	Via      Via
}

// RelatedIncident is the latest unresolved incident in the alert's namespace that started within
// 30 min before it and shares a service or one call edge. Never two hops, never across namespaces.
// The caller passes only same-cluster candidates.
func RelatedIncident(a AlertRef, open []incidents.OpenIncident, g CallGraph) *Relation {
	if len(a.Subjects) == 0 {
		return nil
	}
	edges := g[a.Namespace]
	var matches []Relation
	for _, c := range open {
		if c.Namespace != a.Namespace || c.Resolved || c.StartedAt > a.StartsAt || a.StartsAt-c.StartedAt > windowMs {
			continue
		}
		if via, ok := viaFor(a.Subjects, c.Subjects, edges); ok {
			matches = append(matches, Relation{c, via})
		}
	}
	if len(matches) == 0 {
		return nil
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].Incident.StartedAt > matches[j].Incident.StartedAt })
	return &matches[0]
}

func viaFor(as, bs []string, edges []Edge) (Via, bool) {
	for _, a := range as {
		for _, b := range bs {
			if a == b {
				return Via{SameService: true}, true
			}
			for _, e := range edges {
				if (e.From == a && e.To == b) || (e.From == b && e.To == a) {
					return Via{Edge: e}, true
				}
			}
		}
	}
	return Via{}, false
}

func DescribeVia(v Via) string {
	if v.SameService {
		return "same service"
	}
	return v.Edge.From + " → " + v.Edge.To
}
