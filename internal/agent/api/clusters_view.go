package api

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/redact"
)

// What k8s_cluster_inventory({detail: true}) answers, read into the contract's own types.
// onboarding.Inventory drops what this page needs (system, ready, schedule, chart, path, service type and
// ports, ingress hosts), so the raw answer is decoded here. The tool spells managed_by managedBy, and a
// shallower field shadows the embedded one of the same JSON name, so the two small wrappers below are all
// the mirroring there is.
type (
	rawWorkload struct {
		gen.InventoryWorkload
		ManagedBy gen.ManagedBy `json:"managedBy"`
	}
	rawNamespace struct {
		gen.InventoryNamespace
		Workloads []rawWorkload `json:"workloads"`
	}
	rawInventory struct {
		Scanned    *gen.InventoryScanned `json:"scanned"`
		Namespaces *[]rawNamespace       `json:"namespaces"`
	}
)

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// parseInventory reads the raw tool answer; an "Error: …" text, or JSON that is not an inventory, is an
// error. Every list in the result is [], never null.
func parseInventory(raw string) (gen.Inventory, error) {
	var in rawInventory
	if err := json.Unmarshal([]byte(raw), &in); err != nil || in.Scanned == nil || in.Namespaces == nil {
		return gen.Inventory{}, errors.New("not an inventory")
	}
	out := gen.Inventory{Scanned: *in.Scanned, Namespaces: make([]gen.InventoryNamespace, 0, len(*in.Namespaces))}
	for _, rn := range *in.Namespaces {
		ns := rn.InventoryNamespace
		ns.Workloads = make([]gen.InventoryWorkload, 0, len(rn.Workloads))
		for _, rw := range rn.Workloads {
			w := rw.InventoryWorkload
			w.ManagedBy, w.Images = rw.ManagedBy, orEmpty(w.Images)
			ns.Workloads = append(ns.Workloads, w)
		}
		ns.Services = orEmpty(ns.Services)
		for i := range ns.Services {
			ns.Services[i].Ports, ns.Services[i].Serves = orEmpty(ns.Services[i].Ports), orEmpty(ns.Services[i].Serves)
		}
		ns.Ingresses = orEmpty(ns.Ingresses)
		for i := range ns.Ingresses {
			ns.Ingresses[i].Hosts, ns.Ingresses[i].Backends = orEmpty(ns.Ingresses[i].Hosts), orEmpty(ns.Ingresses[i].Backends)
		}
		out.Namespaces = append(out.Namespaces, ns)
	}
	return out, nil
}

// --- the model: onboarding's JSON is camelCase and omits what is empty; the contract is snake_case and null.

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func gitKey(k *sqsgitops.GitKey) *gen.GitKey {
	if k == nil {
		return nil
	}
	return &gen.GitKey{Path: k.Path, Line: k.Line, Key: k.Key, GitValue: k.GitValue, Drift: k.Drift}
}

// modelView is nil for no model.
func modelView(m *onboarding.ClusterModel) *gen.ClusterModel {
	if m == nil {
		return nil
	}
	out := &gen.ClusterModel{Nodes: []gen.ModelNode{}, Edges: []gen.ModelEdge{}, External: []gen.ExternalHost{}, Unknowns: redactAll(m.Unknowns), ChangeAt: map[string]gen.ModelChange{}}
	out.Snapshot.AppliedRevision, out.Snapshot.RepoRevision = m.Snapshot.AppliedRevision, m.Snapshot.RepoRevision
	out.Snapshot.At, _ = time.Parse(time.RFC3339, m.Snapshot.At) // the model's own ISO string; a bad one is the zero time
	for _, n := range m.Nodes {
		out.Nodes = append(out.Nodes, gen.ModelNode{Id: n.ID, Kind: n.Kind, Namespace: n.Namespace, Host: nilIfEmpty(n.Host), Name: nilIfEmpty(n.Name), WorkloadKind: nilIfEmpty(n.WorkloadKind)})
	}
	for _, e := range m.Edges {
		ev := make([]gen.Evidence, 0, len(e.Evidence))
		for _, x := range e.Evidence {
			ev = append(ev, gen.Evidence{Type: x.Type, Ref: nilIfEmpty(x.Ref), Query: nilIfEmpty(x.Query), Workload: nilIfEmpty(x.Workload), Via: nilIfEmpty(x.Via)})
		}
		out.Edges = append(out.Edges, gen.ModelEdge{From: e.From, To: e.To, Kind: e.Kind, Certainty: e.Certainty, Role: nilIfEmpty(e.Role), Evidence: ev})
	}
	for _, x := range m.External {
		out.External = append(out.External, gen.ExternalHost{Workload: x.Workload, Host: x.Host, Via: x.Via})
	}
	for _, c := range m.ChangeAt {
		out.ChangeAt[c.ID] = gen.ModelChange{Image: gitKey(c.Image), Replicas: gitKey(c.Replicas)}
	}
	return out
}

// redactAll is a copy of texts with every URL in them made safe (never nil).
func redactAll(texts []string) []string {
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = redact.URLs(t)
	}
	return out
}
