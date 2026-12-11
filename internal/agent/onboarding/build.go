package onboarding

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// LocateMaxTargets is the worker's `locate` parser ceiling: a request of more is dropped as poison.
const LocateMaxTargets = 50

// Locator is the GitOps `locate` op (3e plugs it in; nil = GitOps not configured, an unknowns line).
// An empty pathPrefix is the worker's default prefix.
type Locator interface {
	Locate(ctx context.Context, targets []sqsgitops.Target, pathPrefix string) (sqsgitops.Payload, error)
}

// Sources is everything the model reads, each source failing open.
type Sources struct {
	Tools   mcpclient.Tools
	Graphs  *correlation.Graphs // nil = no call graph
	Locator Locator
	// Overlay is a HelmRelease's overlay pathPrefix on the ctx's cluster (the remediator's
	// resolveOverlayPath); ok=false is "could not tell".
	Overlay func(ctx context.Context, hr sqsgitops.HelmRef) (string, bool)
	Reg     cluster.Registry
	Now     func() time.Time
}

func (s Sources) inventory(ctx context.Context, ns string) string {
	args := map[string]any{"detail": true}
	if ns != "" {
		args = map[string]any{"namespace": ns}
	}
	raw, err := s.Tools.CallTool(ctx, "k8s_cluster_inventory", args)
	if err != nil {
		return "Error: " + err.Error()
	}
	return raw
}

// BuildClusterModel reads the sources for a cluster ("" in single-cluster mode) and namespace
// ("" = all); nil when the inventory is unreadable.
func BuildClusterModel(ctx context.Context, s Sources, clusterName, ns string) *ClusterModel {
	if s.Reg.Strict {
		ctx = cluster.WithCluster(ctx, &clusterName)
	}
	var graph correlation.CallGraph
	var hasGraph bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if s.Graphs != nil { // a panic is no graph, as a failed read is
			_ = safe.Call(ctx, "onboarding call graph", func() error { graph, hasGraph = s.Graphs.ServiceGraph(ctx, clusterName); return nil })
		}
	}()
	raw := s.inventory(ctx, ns)
	wg.Wait()
	inv, ok := ParseInventory(raw)
	if !ok {
		slog.Warn("onboarding: inventory unreadable", "scope", orElse(ns, "the cluster"), "answer", jsstr.Cut16(raw, 160))
		return nil
	}
	in := AssembleInput{Inventory: inv, Graph: graph, HasGraph: hasGraph, At: isoMs(s.now())}
	if s.Locator != nil {
		in.HasLocate, in.Locate = true, s.locateAll(ctx, inv, clusterName)
	}
	return AssembleModel(in)
}

func (s Sources) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func isoMs(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

type chunk struct {
	prefix  string
	targets []sqsgitops.Target
}

// targetsByPrefix groups the inventory's HelmRelease-managed workloads by overlay prefix, in first-seen order.
func (s Sources) targetsByPrefix(ctx context.Context, inv Inventory) ([]string, map[string][]sqsgitops.Target) {
	var order []string
	byPrefix := map[string][]sqsgitops.Target{}
	for _, ns := range inv.Namespaces {
		for _, w := range ns.Workloads {
			if w.ManagedBy.Type != "helmrelease" {
				continue
			}
			hr := sqsgitops.HelmRef{Name: w.ManagedBy.Name, Namespace: w.ManagedBy.Namespace}
			prefix := ""
			if s.Overlay != nil {
				prefix, _ = s.Overlay(ctx, hr)
			}
			if _, seen := byPrefix[prefix]; !seen {
				order = append(order, prefix)
			}
			if !hasTarget(byPrefix[prefix], hr) {
				byPrefix[prefix] = append(byPrefix[prefix], sqsgitops.Target{Name: hr.Name, Namespace: hr.Namespace, Current: currentOf(w)})
			}
		}
	}
	return order, byPrefix
}

func currentOf(w Workload) sqsgitops.Current {
	cur := sqsgitops.Current{}
	if len(w.Images) > 0 {
		cur.Image = w.Images[0]
	}
	if w.Desired != nil {
		d := *w.Desired
		cur.Replicas = &d
	}
	return cur
}

// locateAll sends one locate per distinct overlay prefix, in chunks of LocateMaxTargets.
func (s Sources) locateAll(ctx context.Context, inv Inventory, clusterName string) []LocateOutcome {
	order, byPrefix := s.targetsByPrefix(ctx, inv)
	var chunks []chunk
	for _, p := range order {
		ts := byPrefix[p]
		for i := 0; i < len(ts); i += LocateMaxTargets {
			chunks = append(chunks, chunk{p, ts[i:min(i+LocateMaxTargets, len(ts))]})
		}
	}
	out := make([]LocateOutcome, len(chunks))
	var wg sync.WaitGroup
	for i, c := range chunks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := safe.Call(ctx, "onboarding locate", func() error { out[i] = s.locate(ctx, c, clusterName); return nil }); err != nil {
				out[i] = LocateOutcome{PathPrefix: c.prefix, Err: err.Error()}
			}
		}()
	}
	wg.Wait()
	return out
}

func hasTarget(ts []sqsgitops.Target, hr sqsgitops.HelmRef) bool {
	for _, t := range ts {
		if t.Name == hr.Name && t.Namespace == hr.Namespace {
			return true
		}
	}
	return false
}

func (s Sources) locate(ctx context.Context, c chunk, clusterName string) LocateOutcome {
	o := LocateOutcome{PathPrefix: c.prefix}
	// Off the local cluster an unresolved overlay never falls back to the whole repo (TS overlayRefusal).
	if s.Reg.Strict && clusterName != s.Reg.Local && c.prefix == "" {
		o.Payload = sqsgitops.Payload{Reason: fmt.Sprintf("cannot tell which overlay in the repository is %s's", clusterName)}
		return o
	}
	p, err := s.Locator.Locate(ctx, c.targets, c.prefix)
	switch {
	case err != nil:
		o.Err = err.Error()
	case p.OK && p.Op != sqsgitops.OpLocate:
		o.Payload = sqsgitops.Payload{Reason: "unexpected op " + p.Op}
	default:
		o.Payload = p
	}
	return o
}

// TourNamespace is the namespace a tour mention names, matched against the live namespace list; "" when none.
func TourNamespace(ctx context.Context, t mcpclient.Tools, text string) string {
	raw, err := t.CallTool(ctx, "k8s_cluster_inventory", map[string]any{})
	if err != nil {
		return ""
	}
	var v struct {
		Namespaces []struct {
			Name string `json:"name"`
		} `json:"namespaces"`
	}
	if json.Unmarshal([]byte(raw), &v) != nil {
		return ""
	}
	names := make([]string, len(v.Namespaces))
	for i, n := range v.Namespaces {
		names[i] = n.Name
	}
	return NamespaceNamed(text, names)
}
