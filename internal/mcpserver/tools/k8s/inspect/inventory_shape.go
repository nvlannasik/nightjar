package inspect

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// The wire objects shapeInventory reads, with exactly the members it names.
type objMeta struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Labels    map[string]string `json:"labels"`
}

type podSpecHolder struct {
	Metadata struct {
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Containers []struct {
			Image string `json:"image"`
			containerEnv
		} `json:"containers"`
	} `json:"spec"`
}

func (t podSpecHolder) containers() []containerEnv {
	out := make([]containerEnv, len(t.Spec.Containers))
	for i, c := range t.Spec.Containers {
		out[i] = c.containerEnv
	}
	return out
}

// images is the distinct non-empty images, in order.
func (t podSpecHolder) images() []string {
	out := []string{}
	for _, c := range t.Spec.Containers {
		if c.Image != "" && !slices.Contains(out, c.Image) {
			out = append(out, c.Image)
		}
	}
	return out
}

type workloadObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Replicas *int          `json:"replicas"`
		Template podSpecHolder `json:"template"`
	} `json:"spec"`
	Status struct {
		ReadyReplicas          *int `json:"readyReplicas"`
		NumberReady            *int `json:"numberReady"`
		DesiredNumberScheduled *int `json:"desiredNumberScheduled"`
	} `json:"status"`
}

type cronObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Schedule    string `json:"schedule"`
		JobTemplate struct {
			Spec struct {
				Template podSpecHolder `json:"template"`
			} `json:"spec"`
		} `json:"jobTemplate"`
	} `json:"spec"`
}

type serviceObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Type     string            `json:"type"`
		Selector map[string]string `json:"selector"`
		Ports    []struct {
			Port       int             `json:"port"`
			Protocol   *string         `json:"protocol"`
			TargetPort json.RawMessage `json:"targetPort"`
		} `json:"ports"`
	} `json:"spec"`
}

type backendRef struct {
	Service *struct {
		Name string `json:"name"`
	} `json:"service"`
}

type ingressObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		DefaultBackend backendRef `json:"defaultBackend"`
		Rules          []struct {
			Host string `json:"host"`
			HTTP struct {
				Paths []struct {
					Backend backendRef `json:"backend"`
				} `json:"paths"`
			} `json:"http"`
		} `json:"rules"`
	} `json:"spec"`
}

type kustomizationObj struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec   struct{ Path string } `json:"spec"`
	Status struct {
		LastAppliedRevision string `json:"lastAppliedRevision"`
	} `json:"status"`
}

type inventoryInput struct {
	namespaces                            []string
	deployments, statefulsets, daemonsets []workloadObj
	cronjobs                              []cronObj
	services                              []serviceObj
	ingresses                             []ingressObj
	kustomizations                        []kustomizationObj           // nil: the CR list was refused, paths are absent
	configMaps                            map[string]map[string]string // nil: the read was refused
	allServices                           []string                     // nil: the Services listed
	complete                              bool
}

// What shapeInventory returns.
type ownerRef struct {
	Type      string  `json:"type"`
	Name      string  `json:"name,omitempty"`
	Namespace *string `json:"namespace,omitempty"`
	Chart     string  `json:"chart,omitempty"`
	Path      string  `json:"path,omitempty"`
}

type workloadRow struct {
	Kind     string   `json:"kind"`
	Name     string   `json:"name"`
	Ready    *int     `json:"ready"`
	Desired  *int     `json:"desired"`
	Images   []string `json:"images"`
	Managed  ownerRef `json:"managedBy"`
	Schedule string   `json:"schedule,omitempty"`
	envDepsResult
}

type serviceRow struct {
	Name  string   `json:"name"`
	Type  string   `json:"type"`
	Serve []string `json:"serves"`
	Ports []string `json:"ports"`
}

type backend struct {
	Host    string `json:"host"`
	Service string `json:"service"`
}

type ingressRow struct {
	Name     string    `json:"name"`
	Hosts    []string  `json:"hosts"`
	Backends []backend `json:"backends"`
}

type nsRow struct {
	Name      string        `json:"name"`
	System    bool          `json:"system"`
	Workloads []workloadRow `json:"workloads"`
	Services  []serviceRow  `json:"services"`
	Ingresses []ingressRow  `json:"ingresses"`
}

type invScanned struct {
	Namespaces int  `json:"namespaces"`
	Complete   bool `json:"complete"`
	ConfigMaps bool `json:"configMaps"`
}

type fluxRevision struct {
	Kustomization string `json:"kustomization"`
	Revision      string `json:"revision"`
}

type inventory struct {
	Scanned      invScanned     `json:"scanned"`
	Namespaces   []nsRow        `json:"namespaces"`
	FluxRevision []fluxRevision `json:"fluxRevisions"`
}

var systemNamespaces = []string{"kube-system", "kube-public", "kube-node-lease", "flux-system"}

func managedBy(labels map[string]string, paths map[string]string) ownerRef {
	v := k8s.GitOpsVerdictOf(labels, "")
	chart := labels["helm.sh/chart"]
	switch {
	case !v.Managed:
		return ownerRef{Type: "unmanaged"}
	case v.Source == "flux-helmrelease":
		return ownerRef{Type: "helmrelease", Name: v.HelmRelease.Name, Namespace: &v.HelmRelease.Namespace, Chart: chart}
	case v.Source == "flux-kustomization":
		return ownerRef{Type: "kustomization", Name: v.Kustomization.Name, Namespace: &v.Kustomization.Namespace, Path: paths[v.Kustomization.Namespace+"/"+v.Kustomization.Name]}
	}
	return ownerRef{Type: "helm", Chart: chart}
}

// portText is `${port}/${protocol ?? "TCP"}` plus `→${targetPort}` when it differs from port.
func portText(port int, protocol *string, target json.RawMessage) string {
	proto := "TCP"
	if protocol != nil {
		proto = *protocol
	}
	s := fmt.Sprintf("%d/%s", port, proto)
	var n json.Number
	var str string
	switch {
	case len(target) == 0 || string(target) == "null":
	case json.Unmarshal(target, &str) == nil: // a name always differs from a number
		s += "→" + str
	case json.Unmarshal(target, &n) == nil:
		if f, _ := n.Float64(); f != float64(port) {
			s += "→" + n.String()
		}
	}
	return s
}

func serviceSet(in inventoryInput) map[string]bool {
	set := map[string]bool{}
	if in.allServices != nil {
		for _, s := range in.allServices {
			set[s] = true
		}
		return set
	}
	for _, s := range in.services {
		set[s.Metadata.Namespace+"/"+s.Metadata.Name] = true
	}
	return set
}

func intOrZero(v *int) *int {
	if v == nil {
		z := 0
		return &z
	}
	return v
}

// addWorkloads files every workload under its namespace, kinds in this order.
func addWorkloads(in inventoryInput, byNs map[string]*nsRow) {
	paths := map[string]string{}
	for _, k := range in.kustomizations {
		if k.Spec.Path != "" {
			paths[k.Metadata.Namespace+"/"+k.Metadata.Name] = k.Spec.Path
		}
	}
	svcSet := serviceSet(in)
	add := func(kind string, o objMeta, t podSpecHolder, ready, desired *int, schedule string) {
		if ns := byNs[o.Namespace]; ns != nil {
			ns.Workloads = append(ns.Workloads, workloadRow{kind, o.Name, ready, desired, t.images(), managedBy(o.Labels, paths), schedule,
				envDeps(t.containers(), o.Namespace, svcSet, in.configMaps)})
		}
	}
	for _, d := range in.deployments {
		add("Deployment", d.Metadata, d.Spec.Template, intOrZero(d.Status.ReadyReplicas), d.Spec.Replicas, "")
	}
	for _, s := range in.statefulsets {
		add("StatefulSet", s.Metadata, s.Spec.Template, intOrZero(s.Status.ReadyReplicas), s.Spec.Replicas, "")
	}
	for _, d := range in.daemonsets {
		add("DaemonSet", d.Metadata, d.Spec.Template, intOrZero(d.Status.NumberReady), d.Status.DesiredNumberScheduled, "")
	}
	for _, c := range in.cronjobs {
		add("CronJob", c.Metadata, c.Spec.JobTemplate.Spec.Template, nil, nil, c.Spec.Schedule)
	}
}

func shapeInventory(in inventoryInput) inventory {
	byNs := map[string]*nsRow{}
	var order []string
	for _, name := range in.namespaces {
		if _, dup := byNs[name]; !dup {
			order = append(order, name)
		}
		byNs[name] = &nsRow{Name: name, System: slices.Contains(systemNamespaces, name), Workloads: []workloadRow{}, Services: []serviceRow{}, Ingresses: []ingressRow{}}
	}
	addWorkloads(in, byNs)
	shapeNetwork(in, byNs)
	rows := make([]nsRow, 0, len(order))
	for _, n := range order {
		rows = append(rows, *byNs[n])
	}
	sort.SliceStable(rows, func(i, j int) bool { // system namespaces last, then by name
		if rows[i].System != rows[j].System {
			return !rows[i].System
		}
		return rows[i].Name < rows[j].Name
	})
	revisions := []fluxRevision{}
	for _, k := range in.kustomizations {
		if k.Status.LastAppliedRevision != "" {
			revisions = append(revisions, fluxRevision{k.Metadata.Namespace + "/" + k.Metadata.Name, k.Status.LastAppliedRevision})
		}
	}
	return inventory{invScanned{len(rows), in.complete, in.configMaps != nil}, rows, revisions}
}
