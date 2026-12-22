package api

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// inventory is k8s_cluster_inventory's {detail: true} answer as the contract names it. onboarding.Inventory
// drops what this page needs (system, ready, schedule, chart, path, service type and ports, ingress hosts),
// so the raw answer is decoded here; the mcp-server's own golden answers are decoded in the tests.
type inventory struct {
	Scanned struct {
		Namespaces int  `json:"namespaces"`
		Complete   bool `json:"complete"`
	} `json:"scanned"`
	Namespaces []invNamespace `json:"namespaces"`
}

type invNamespace struct {
	Name      string        `json:"name"`
	System    bool          `json:"system"`
	Workloads []invWorkload `json:"workloads"`
	Services  []invService  `json:"services"`
	Ingresses []invIngress  `json:"ingresses"`
}

type invWorkload struct {
	Kind      string   `json:"kind"`
	Name      string   `json:"name"`
	Ready     *int     `json:"ready"`
	Desired   *int     `json:"desired"`
	Images    []string `json:"images"`
	ManagedBy invOwner `json:"managed_by"`
	Schedule  *string  `json:"schedule"`
}

type invOwner struct {
	Type      string  `json:"type"`
	Name      *string `json:"name"`
	Namespace *string `json:"namespace"`
	Chart     *string `json:"chart"`
	Path      *string `json:"path"`
}

type invService struct {
	Name   string   `json:"name"`
	Type   string   `json:"type"`
	Ports  []string `json:"ports"`
	Serves []string `json:"serves"`
}

type invIngress struct {
	Name     string       `json:"name"`
	Hosts    []string     `json:"hosts"`
	Backends []invBackend `json:"backends"`
}

type invBackend struct {
	Host    string `json:"host"`
	Service string `json:"service"`
}

// UnmarshalJSON reads the tool's managedBy into managed_by, the one name the two shapes spell differently.
func (w *invWorkload) UnmarshalJSON(b []byte) error {
	type plain invWorkload
	aux := struct {
		*plain
		ManagedBy invOwner `json:"managedBy"`
	}{plain: (*plain)(w)}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	w.ManagedBy = aux.ManagedBy
	return nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// parseInventory reads the raw tool answer; an "Error: …" text, or JSON that is not an inventory, is an error.
// Every list in the result is [], never null.
func parseInventory(raw string) (inventory, error) {
	var probe struct {
		Scanned    *json.RawMessage   `json:"scanned"`
		Namespaces *[]json.RawMessage `json:"namespaces"`
	}
	var inv inventory
	if json.Unmarshal([]byte(raw), &probe) != nil || probe.Scanned == nil || probe.Namespaces == nil {
		return inv, errors.New("not an inventory")
	}
	if err := json.Unmarshal([]byte(raw), &inv); err != nil {
		return inventory{}, err
	}
	if inv.Namespaces == nil {
		inv.Namespaces = []invNamespace{}
	}
	for i := range inv.Namespaces {
		n := &inv.Namespaces[i]
		if n.Workloads == nil {
			n.Workloads = []invWorkload{}
		}
		for j := range n.Workloads {
			n.Workloads[j].Images = orEmpty(n.Workloads[j].Images)
		}
		if n.Services == nil {
			n.Services = []invService{}
		}
		for j := range n.Services {
			n.Services[j].Ports, n.Services[j].Serves = orEmpty(n.Services[j].Ports), orEmpty(n.Services[j].Serves)
		}
		if n.Ingresses == nil {
			n.Ingresses = []invIngress{}
		}
		for j := range n.Ingresses {
			g := &n.Ingresses[j]
			g.Hosts = orEmpty(g.Hosts)
			if g.Backends == nil {
				g.Backends = []invBackend{}
			}
		}
	}
	return inv, nil
}

// --- the model: onboarding's JSON is camelCase and omits what is empty; the contract is snake_case and null.

type modelOut struct {
	Snapshot struct {
		At              string  `json:"at"`
		AppliedRevision *string `json:"applied_revision"`
		RepoRevision    *string `json:"repo_revision"`
	} `json:"snapshot"`
	Nodes    []nodeOut             `json:"nodes"`
	Edges    []edgeOut             `json:"edges"`
	External []onboarding.External `json:"external"`
	Unknowns []string              `json:"unknowns"`
	ChangeAt map[string]changeOut  `json:"change_at"`
}

type nodeOut struct {
	ID           string  `json:"id"`
	Kind         string  `json:"kind"`
	Namespace    string  `json:"namespace"`
	Host         *string `json:"host"`
	Name         *string `json:"name"`
	WorkloadKind *string `json:"workload_kind"`
}

type edgeOut struct {
	From      string        `json:"from"`
	To        string        `json:"to"`
	Kind      string        `json:"kind"`
	Certainty string        `json:"certainty"`
	Role      *string       `json:"role"`
	Evidence  []evidenceOut `json:"evidence"`
}

type evidenceOut struct {
	Type     string  `json:"type"`
	Ref      *string `json:"ref"`
	Query    *string `json:"query"`
	Workload *string `json:"workload"`
	Via      *string `json:"via"`
}

type changeOut struct {
	Image    *gitKeyOut `json:"image"`
	Replicas *gitKeyOut `json:"replicas"`
}

type gitKeyOut struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Key      string `json:"key"`
	GitValue string `json:"git_value"`
	Drift    bool   `json:"drift"`
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func gitKey(k *sqsgitops.GitKey) *gitKeyOut {
	if k == nil {
		return nil
	}
	return &gitKeyOut{k.Path, k.Line, k.Key, k.GitValue, k.Drift}
}

// modelView is nil for no model.
func modelView(m *onboarding.ClusterModel) *modelOut {
	if m == nil {
		return nil
	}
	out := &modelOut{Nodes: []nodeOut{}, Edges: []edgeOut{}, External: m.External, Unknowns: orEmpty(m.Unknowns), ChangeAt: map[string]changeOut{}}
	if out.External == nil {
		out.External = []onboarding.External{}
	}
	out.Snapshot.At, out.Snapshot.AppliedRevision, out.Snapshot.RepoRevision = m.Snapshot.At, m.Snapshot.AppliedRevision, m.Snapshot.RepoRevision
	if at, err := time.Parse(time.RFC3339, m.Snapshot.At); err == nil {
		out.Snapshot.At = at.Format(time.RFC3339Nano) // the contract's date-time, without the model's fixed milliseconds
	}
	for _, n := range m.Nodes {
		out.Nodes = append(out.Nodes, nodeOut{n.ID, n.Kind, n.Namespace, nilIfEmpty(n.Host), nilIfEmpty(n.Name), nilIfEmpty(n.WorkloadKind)})
	}
	for _, e := range m.Edges {
		ev := make([]evidenceOut, 0, len(e.Evidence))
		for _, x := range e.Evidence {
			ev = append(ev, evidenceOut{x.Type, nilIfEmpty(x.Ref), nilIfEmpty(x.Query), nilIfEmpty(x.Workload), nilIfEmpty(x.Via)})
		}
		out.Edges = append(out.Edges, edgeOut{e.From, e.To, e.Kind, e.Certainty, nilIfEmpty(e.Role), ev})
	}
	for _, c := range m.ChangeAt {
		out.ChangeAt[c.ID] = changeOut{gitKey(c.Image), gitKey(c.Replicas)}
	}
	return out
}
