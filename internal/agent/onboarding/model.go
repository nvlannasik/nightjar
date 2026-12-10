package onboarding

import (
	"fmt"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/correlation"
)

// NodeID builders; the ids are part of the model's JSON.
func wlID(ns, name string) string   { return "wl/" + ns + "/" + name }
func svcID(ns, name string) string  { return "svc/" + ns + "/" + name }
func hostID(ns, host string) string { return "host/" + ns + "/" + host }

// AssembleInput is what the sources returned. Graph nil = unavailable; Locate nil = GitOps not configured.
type AssembleInput struct {
	Inventory Inventory
	Graph     correlation.CallGraph
	HasGraph  bool
	Locate    []LocateOutcome
	HasLocate bool
	At        string
}

type builder struct {
	nodes    []Node
	seen     map[string]bool
	edges    []Edge
	unknowns []string
	external []External
}

func (b *builder) add(n Node) {
	if !b.seen[n.ID] {
		b.seen[n.ID] = true
		b.nodes = append(b.nodes, n)
	}
}

func (b *builder) unknown(f string, a ...any) { b.unknowns = append(b.unknowns, fmt.Sprintf(f, a...)) }

func shaOf(rev string) string {
	if _, after, ok := strings.Cut(rev, "sha1:"); ok {
		return after
	}
	return rev
}

// AssembleModel builds the model from the sources' data: entry points first (Ingress → Service →
// workload), observed calls, configured dependencies, then where to change each HelmRelease's keys.
func AssembleModel(in AssembleInput) *ClusterModel {
	inv := in.Inventory
	b := &builder{seen: map[string]bool{}}
	if !inv.Scanned.Complete {
		b.unknown("the inventory is partial (scan ceiling after %d namespace(s)) — what is missing is not shown", inv.Scanned.Namespaces)
	}
	if inv.Scanned.ConfigMaps != nil && !*inv.Scanned.ConfigMaps {
		b.unknown("ConfigMaps could not be read — dependencies come from literal env only")
	}
	for _, ns := range inv.Namespaces {
		b.namespace(ns)
	}
	b.calls(inv, in)
	cm := &ClusterModel{Nodes: b.nodes, Edges: b.edges, External: b.external, ChangeAt: ChangeAt{}}
	applied, repo := b.revisions(inv, in, cm)
	cm.Snapshot = Snapshot{At: in.At, AppliedRevision: applied, RepoRevision: repo}
	cm.Unknowns = b.unknowns
	return Validate(cm)
}

func (b *builder) namespace(ns InventoryNamespace) {
	for _, w := range ns.Workloads {
		b.add(Node{ID: wlID(ns.Name, w.Name), Kind: "workload", Namespace: ns.Name, Name: w.Name, WorkloadKind: w.Kind})
	}
	for _, s := range ns.Services {
		b.add(Node{ID: svcID(ns.Name, s.Name), Kind: "service", Namespace: ns.Name, Name: s.Name})
		for _, w := range s.Serves {
			b.edges = append(b.edges, Edge{From: svcID(ns.Name, s.Name), To: wlID(ns.Name, w), Kind: "routes", Certainty: "declared", Evidence: []Evidence{{Type: "k8s", Ref: "Service/" + ns.Name + "/" + s.Name}}})
		}
	}
	for _, i := range ns.Ingresses {
		for _, bk := range i.Backends {
			b.add(Node{ID: hostID(ns.Name, bk.Host), Kind: "host", Namespace: ns.Name, Host: bk.Host})
			b.edges = append(b.edges, Edge{From: hostID(ns.Name, bk.Host), To: svcID(ns.Name, bk.Service), Kind: "routes", Certainty: "declared", Evidence: []Evidence{{Type: "k8s", Ref: "Ingress/" + ns.Name + "/" + i.Name}}})
		}
	}
	for _, w := range ns.Workloads {
		for _, d := range w.DependsOn {
			b.add(Node{ID: svcID(d.Namespace, d.Service), Kind: "service", Namespace: d.Namespace, Name: d.Service})
			b.edges = append(b.edges, Edge{From: wlID(ns.Name, w.Name), To: svcID(d.Namespace, d.Service), Kind: "depends", Certainty: "configured", Role: d.Role, Evidence: []Evidence{{Type: "env", Workload: w.Name, Via: d.Via}}})
		}
		for _, h := range w.ExternalHosts {
			b.external = append(b.external, External{Workload: w.Name, Host: h.Host, Via: h.Via})
		}
		for _, u := range w.Unresolved {
			b.unknown("`%s` env %s names `%s`, which is not a Service in this cluster", w.Name, u.Via, u.Host)
		}
	}
}

// resolve: a call-graph name is a Service (→ the workloads it serves) or a workload; else none.
func (b *builder) resolve(inv Inventory, ns, name string) []string {
	for _, n := range inv.Namespaces {
		if n.Name != ns {
			continue
		}
		for _, s := range n.Services {
			if s.Name == name {
				out := []string{}
				for _, w := range s.Serves {
					out = append(out, wlID(ns, w))
				}
				return out
			}
		}
	}
	if b.seen[wlID(ns, name)] {
		return []string{wlID(ns, name)}
	}
	return nil
}

func (b *builder) calls(inv Inventory, in AssembleInput) {
	if !in.HasGraph {
		b.unknown("call graph unavailable (Prometheus) — no observed calls are shown")
		return
	}
	for _, ns := range inv.Namespaces {
		for _, e := range in.Graph[ns.Name] {
			from, to := b.resolve(inv, ns.Name, e.From), b.resolve(inv, ns.Name, e.To)
			if len(from) == 0 {
				b.unknown("the call graph names `%s` in %s, which is neither a Service nor a workload there", e.From, ns.Name)
			}
			if len(to) == 0 {
				b.unknown("the call graph names `%s` in %s, which is neither a Service nor a workload there", e.To, ns.Name)
			}
			for _, f := range from {
				for _, t := range to {
					b.edges = append(b.edges, Edge{From: f, To: t, Kind: "calls", Certainty: "observed", Evidence: []Evidence{{Type: "metric", Query: correlation.CallGraphQuery}}})
				}
			}
		}
	}
}

// revisions fills changeAt from the locate outcomes and returns the applied and repo revisions.
func (b *builder) revisions(inv Inventory, in AssembleInput, cm *ClusterModel) (applied, repo *string) {
	var revs []string
	for _, r := range inv.FluxRevisions {
		if !contains(revs, r.Revision) {
			revs = append(revs, r.Revision)
		}
	}
	if len(revs) == 1 {
		applied = &revs[0]
	}
	if len(revs) > 1 {
		b.unknown("Kustomizations are at different revisions (%s)", strings.Join(revs, ", "))
	}
	if !in.HasLocate {
		b.unknown("GitOps is not configured — where-to-change is unavailable")
	}
	for _, o := range in.Locate {
		where := o.PathPrefix
		if where == "" {
			where = "the default prefix"
		}
		switch {
		case o.Err != "":
			b.unknown("could not locate HelmRelease files under %s: %s", where, o.Err)
		case !o.Payload.OK:
			b.unknown("could not locate HelmRelease files under %s: %s", where, o.Payload.Reason)
		default:
			if repo == nil {
				r := o.Payload.Revision
				repo = &r
			}
			b.changeAt(inv, o, cm)
		}
	}
	if applied != nil && repo != nil {
		a := shaOf(*applied)
		if !strings.HasPrefix(*repo, a) && !strings.HasPrefix(a, *repo) {
			b.unknown("the repo is ahead of what Flux applied (%s vs %s) — line numbers are for the repo head", *applied, jsHead(*repo, 12))
		}
	}
	return applied, repo
}

func (b *builder) changeAt(inv Inventory, o LocateOutcome, cm *ClusterModel) {
	for _, r := range o.Payload.Releases {
		b.unknowns = append(b.unknowns, r.Notes...)
		if r.Keys.Image == nil && r.Keys.Replicas == nil {
			continue
		}
		for _, ns := range inv.Namespaces {
			for _, w := range ns.Workloads {
				if w.ManagedBy.Type == "helmrelease" && w.ManagedBy.Name == r.Name && w.ManagedBy.Namespace == r.Namespace {
					cm.setChange(wlID(ns.Name, w.Name), Keys{Image: r.Keys.Image, Replicas: r.Keys.Replicas})
				}
			}
		}
	}
}

func (m *ClusterModel) setChange(id string, k Keys) {
	for i := range m.ChangeAt {
		if m.ChangeAt[i].ID == id {
			m.ChangeAt[i].Keys = k
			return
		}
	}
	m.ChangeAt = append(m.ChangeAt, ChangeEntry{ID: id, Keys: k})
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func jsHead(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Validate drops edges with no evidence or a dangling endpoint (each becomes an unknowns line),
// merges duplicates' evidence, and de-duplicates the unknowns.
func Validate(m *ClusterModel) *ClusterModel {
	ids := map[string]bool{}
	for _, n := range m.Nodes {
		ids[n.ID] = true
	}
	edges, dropped := mergeEdges(m.Edges, ids)
	out := *m
	out.Edges = edges
	out.Unknowns = []string{}
	for _, u := range append(append([]string{}, m.Unknowns...), dropped...) {
		if !contains(out.Unknowns, u) {
			out.Unknowns = append(out.Unknowns, u)
		}
	}
	if out.Nodes == nil {
		out.Nodes = []Node{}
	}
	if out.External == nil {
		out.External = []External{}
	}
	if out.ChangeAt == nil {
		out.ChangeAt = ChangeAt{}
	}
	return &out
}

func mergeEdges(in []Edge, ids map[string]bool) ([]Edge, []string) {
	var dropped []string
	merged := map[string]*Edge{}
	var order []string
	for _, e := range in {
		switch {
		case len(e.Evidence) == 0:
			dropped = append(dropped, fmt.Sprintf("dropped %s edge %s → %s: no evidence", e.Kind, e.From, e.To))
			continue
		case !ids[e.From] || !ids[e.To]:
			dropped = append(dropped, fmt.Sprintf("dropped %s edge %s → %s: an endpoint is not in the model", e.Kind, e.From, e.To))
			continue
		}
		key := e.Kind + "\x00" + e.From + "\x00" + e.To
		if seen, ok := merged[key]; ok {
			seen.Evidence = appendNew(seen.Evidence, e.Evidence)
			continue
		}
		c := e
		c.Evidence = append([]Evidence{}, e.Evidence...)
		merged[key] = &c
		order = append(order, key)
	}
	out := []Edge{}
	for _, k := range order {
		out = append(out, *merged[k])
	}
	return out, dropped
}

func appendNew(have, more []Evidence) []Evidence {
	for _, ev := range more {
		dup := false
		for _, x := range have {
			dup = dup || x == ev
		}
		if !dup {
			have = append(have, ev)
		}
	}
	return have
}
