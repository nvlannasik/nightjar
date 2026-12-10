// Package onboarding is the cluster model behind the tour's request-flow and where-to-change
// tables (TS agent/onboarding): gathered by CODE from tool data, every edge carrying typed evidence,
// whatever could not be read named in Unknowns. Configured is not observed; unknown is not absent.
package onboarding

import (
	"bytes"
	"encoding/json"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Node is a host, service or workload; only the fields its kind carries are set.
type Node struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"` // host | service | workload
	Namespace    string `json:"namespace"`
	Host         string `json:"host,omitempty"`
	Name         string `json:"name,omitempty"`
	WorkloadKind string `json:"workloadKind,omitempty"`
}

// Evidence is one proof of an edge: k8s (ref), metric (query) or env (workload, via).
type Evidence struct {
	Type     string `json:"type"`
	Ref      string `json:"ref,omitempty"`
	Query    string `json:"query,omitempty"`
	Workload string `json:"workload,omitempty"`
	Via      string `json:"via,omitempty"`
}

// Edge: Kind routes|calls|depends; Certainty observed|configured|declared; Role app|telemetry.
type Edge struct {
	From      string     `json:"from"`
	To        string     `json:"to"`
	Kind      string     `json:"kind"`
	Certainty string     `json:"certainty"`
	Role      string     `json:"role,omitempty"`
	Evidence  []Evidence `json:"evidence"`
}

// External is a host a workload reaches outside the cluster.
type External struct {
	Workload string `json:"workload"`
	Host     string `json:"host"`
	Via      string `json:"via"`
}

// Snapshot pins when the model was built and which revisions it saw.
type Snapshot struct {
	At              string  `json:"at"`
	AppliedRevision *string `json:"appliedRevision"`
	RepoRevision    *string `json:"repoRevision"`
}

// Keys is where a workload's image and replicas are declared in Git.
type Keys struct {
	Image    *sqsgitops.GitKey `json:"image,omitempty"`
	Replicas *sqsgitops.GitKey `json:"replicas,omitempty"`
}

// ChangeEntry is one workload's Keys.
type ChangeEntry struct {
	ID string
	Keys
}

// ChangeAt keeps insertion order, which a Go map would lose: the text rows follow it.
type ChangeAt []ChangeEntry

// MarshalJSON writes the object in order.
func (c ChangeAt) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, e := range c {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := response.Marshal(e.ID)
		v, err := response.Marshal(e.Keys)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Get is the entry for id.
func (c ChangeAt) Get(id string) (Keys, bool) {
	for _, e := range c {
		if e.ID == id {
			return e.Keys, true
		}
	}
	return Keys{}, false
}

// ClusterModel is the model; its JSON is the TS shape the dashboard and the tour read.
type ClusterModel struct {
	Snapshot Snapshot   `json:"snapshot"`
	Nodes    []Node     `json:"nodes"`
	Edges    []Edge     `json:"edges"`
	External []External `json:"external"`
	ChangeAt ChangeAt   `json:"changeAt"`
	Unknowns []string   `json:"unknowns"`
}

// ManagedBy says what manages a workload: helmrelease | kustomization | helm | unmanaged.
type ManagedBy struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// Dependency is a Service a workload's env names.
type Dependency struct {
	Service   string `json:"service"`
	Namespace string `json:"namespace"`
	Via       string `json:"via"`
	Role      string `json:"role"`
}

// Host is an env-named host (external or unresolved).
type Host struct {
	Host string `json:"host"`
	Via  string `json:"via"`
}

// Workload is one inventory workload as the model reads it.
type Workload struct {
	Kind          string       `json:"kind"`
	Name          string       `json:"name"`
	Desired       *int         `json:"desired"`
	Images        []string     `json:"images"`
	ManagedBy     ManagedBy    `json:"managedBy"`
	DependsOn     []Dependency `json:"dependsOn"`
	ExternalHosts []Host       `json:"externalHosts"`
	Unresolved    []Host       `json:"unresolved"`
}

// Service is an inventory Service; Serves names the workloads behind it.
type Service struct {
	Name   string   `json:"name"`
	Serves []string `json:"serves"`
}

// Backend is an Ingress host → Service.
type Backend struct {
	Host    string `json:"host"`
	Service string `json:"service"`
}

// Ingress is an inventory Ingress.
type Ingress struct {
	Name     string    `json:"name"`
	Backends []Backend `json:"backends"`
}

// InventoryNamespace is one namespace of k8s_cluster_inventory's detail payload.
type InventoryNamespace struct {
	Name      string     `json:"name"`
	Workloads []Workload `json:"workloads"`
	Services  []Service  `json:"services"`
	Ingresses []Ingress  `json:"ingresses"`
}

// Inventory is k8s_cluster_inventory's detail payload as the model reads it (mcp-server owns the shape).
type Inventory struct {
	Scanned struct {
		Namespaces int   `json:"namespaces"`
		Complete   bool  `json:"complete"`
		ConfigMaps *bool `json:"configMaps"`
	} `json:"scanned"`
	FluxRevisions []struct {
		Kustomization string `json:"kustomization"`
		Revision      string `json:"revision"`
	} `json:"fluxRevisions"`
	Namespaces []InventoryNamespace `json:"namespaces"`
}

// ParseInventory reads the raw tool answer; false when it is not an inventory (an "Error: …" text).
func ParseInventory(raw string) (Inventory, bool) {
	var probe struct {
		Scanned    *json.RawMessage `json:"scanned"`
		Namespaces *[]any           `json:"namespaces"`
	}
	var inv Inventory
	if json.Unmarshal([]byte(raw), &probe) != nil || probe.Scanned == nil || probe.Namespaces == nil || json.Unmarshal([]byte(raw), &inv) != nil {
		return inv, false
	}
	return inv, true
}

// LocateOutcome is one locate request's answer; Err is a transport failure, Payload a reply.
type LocateOutcome struct {
	PathPrefix string // "" = the worker's default prefix
	Payload    sqsgitops.Payload
	Err        string
}
