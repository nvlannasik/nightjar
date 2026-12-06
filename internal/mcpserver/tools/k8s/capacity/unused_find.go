package capacity

import (
	corev1 "k8s.io/api/core/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// "What is nobody using?" (the kor question), answered against the API server this process already
// talks to. One rule shapes it: a false "unused" is a delete recommendation for something live. So
// references are collected from pod TEMPLATES as well as from running pods: scanning pods alone calls
// every ConfigMap of a scaled-to-zero Deployment garbage, which is the mistake that gets someone paged.

// meta is what every snapshot entry carries.
type meta struct {
	Namespace, Name string
	// Owner is "Certificate/api-tls" when another object controls this one's lifecycle.
	Owner     string
	ManagedBy k8s.ManagedBy
	CreatedAt string // RFC 3339 with milliseconds; an orphan's age turns "unused" into "unused since"
}

type secretLike struct {
	meta
	Type string
}

type serviceLike struct {
	meta
	Type      string
	Addresses int
}

type saLike struct {
	meta
	Secrets, ImagePullSecrets []string
}

type pvcLike struct {
	meta
	Phase, Capacity string
}

type workloadLike struct {
	meta
	Kind string
	// Replicas is spec.replicas (Deployment/StatefulSet) or status.desiredNumberScheduled (DaemonSet).
	Replicas int
}

type podSpecAt struct {
	namespace string
	spec      corev1.PodSpec
}

// snapshot is everything the findings are computed from.
type snapshot struct {
	podSpecs        []podSpecAt // running pods AND every workload pod template: both are reference sources
	configMaps      []meta
	secrets         []secretLike
	pvcs            []pvcLike
	serviceAccounts []saLike
	services        []serviceLike
	workloads       []workloadLike
	ingressSecrets  []string // "namespace/name" of every Secret an Ingress names for TLS
}

type set = map[string]struct{}

type refs struct{ configMaps, secrets, pvcs, serviceAccounts set }

func key(namespace, name string) string { return namespace + "/" + name }

func collectRefs(specs []podSpecAt) refs {
	r := refs{set{}, set{}, set{}, set{}}
	for _, s := range specs {
		one := k8s.RefsOfSpec(s.spec)
		for n := range one.ConfigMaps {
			r.configMaps[key(s.namespace, n)] = struct{}{}
		}
		for n := range one.Secrets {
			r.secrets[key(s.namespace, n)] = struct{}{}
		}
		for n := range one.PVCs {
			r.pvcs[key(s.namespace, n)] = struct{}{}
		}
		if one.ServiceAccount != "" {
			r.serviceAccounts[key(s.namespace, one.ServiceAccount)] = struct{}{}
		}
	}
	return r
}

// Kubernetes and the usual mesh/CA controllers write these into every namespace themselves.
var autoConfigMaps = map[string]bool{"kube-root-ca.crt": true, "istio-ca-root-cert": true, "openshift-service-ca.crt": true}

// helm.sh/release.v1 is Helm's release history (deleting one breaks `helm rollback`) and is
// "unreferenced" by construction; token secrets belong to the ServiceAccount controller.
var managedSecretTypes = map[string]bool{"helm.sh/release.v1": true, "kubernetes.io/service-account-token": true}

// finding is one candidate. Key order is the TypeScript push(): the fields, then provenance.
type finding struct {
	Kind      string        `json:"kind"`
	Namespace string        `json:"namespace"`
	Name      string        `json:"name"`
	Reason    string        `json:"reason"`
	ManagedBy k8s.ManagedBy `json:"managedBy,omitempty"`
	CreatedAt string        `json:"createdAt,omitempty"`
	// ownerSuppressed is set when an ownerReference already explains the object: it never reaches the report.
	ownerSuppressed string
}

// referenceable kinds are the ones whose finding is a claim about REFERENCES ("nothing names this"),
// the only claim a custom resource can falsify. A Service with no endpoints or a Deployment at 0 is a
// claim about STATE, which no CR mention makes untrue.
var referenceable = map[string]bool{"ConfigMap": true, "Secret": true, "PersistentVolumeClaim": true, "ServiceAccount": true}

func newFinding(kind string, m meta, reason string) finding {
	f := finding{Kind: kind, Namespace: m.Namespace, Name: m.Name, Reason: reason, ManagedBy: m.ManagedBy, CreatedAt: m.CreatedAt}
	// Only the referenceable kinds carry an owner in TypeScript: a Service with no endpoints or a
	// workload at 0 is a claim about state, which an owner does not falsify.
	if m.Owner != "" && referenceable[kind] {
		f.ownerSuppressed = "owned by " + m.Owner
	}
	return f
}

func has(s set, ns, name string) bool { _, ok := s[key(ns, name)]; return ok }

func collectFindings(snap snapshot) []finding {
	r := collectRefs(snap.podSpecs)
	// A ServiceAccount keeps its own pull/token secrets alive even when no pod names them.
	for _, sa := range snap.serviceAccounts {
		for _, n := range append(append([]string{}, sa.Secrets...), sa.ImagePullSecrets...) {
			r.secrets[key(sa.Namespace, n)] = struct{}{}
		}
	}
	for _, s := range snap.ingressSecrets {
		r.secrets[s] = struct{}{}
	}
	// An ownerReference is the free half of the cross-check: an operator-CREATED object carries one,
	// and Kubernetes' own garbage collector deletes it with the owner.
	out := []finding{}
	for _, part := range [][]finding{pvcFindings(snap.pvcs, r), serviceFindings(snap.services), workloadFindings(snap.workloads),
		configMapFindings(snap.configMaps, r), secretFindings(snap.secrets, r), serviceAccountFindings(snap.serviceAccounts, r)} {
		out = append(out, part...)
	}
	return out
}

func pvcFindings(pvcs []pvcLike, r refs) []finding {
	var out []finding
	for _, p := range pvcs {
		if has(r.pvcs, p.Namespace, p.Name) {
			continue
		}
		phase, capacity := p.Phase, ""
		if phase == "" {
			phase = "unknown"
		}
		if p.Capacity != "" {
			capacity = ", " + p.Capacity
		}
		out = append(out, newFinding("PersistentVolumeClaim", p.meta, "not mounted by any pod or workload template (phase "+phase+capacity+") — this one costs storage every day it survives"))
	}
	return out
}

func serviceFindings(svcs []serviceLike) []finding {
	var out []finding
	for _, s := range svcs {
		// ExternalName is a DNS alias; it never has endpoints and is not unused for lacking them.
		if s.Type == "ExternalName" || (s.Namespace == "default" && s.Name == "kubernetes") || s.Addresses > 0 {
			continue
		}
		out = append(out, newFinding("Service", s.meta, "no endpoint addresses at all (ready or not-ready) — either nothing matches its selector, or every backing pod is gone"))
	}
	return out
}

func workloadFindings(ws []workloadLike) []finding {
	var out []finding
	for _, w := range ws {
		if w.Replicas != 0 {
			continue
		}
		reason := "scaled to 0 replicas — running nothing, still holding its config, PVCs and quota"
		if w.Kind == "DaemonSet" {
			reason = "desired count is 0 — its nodeSelector/affinity matches no node in this cluster"
		}
		out = append(out, newFinding(w.Kind, w.meta, reason))
	}
	return out
}

func configMapFindings(cms []meta, r refs) []finding {
	var out []finding
	for _, c := range cms {
		if !autoConfigMaps[c.Name] && !has(r.configMaps, c.Namespace, c.Name) {
			out = append(out, newFinding("ConfigMap", c, "no pod or workload template mounts it or reads it via env/envFrom"))
		}
	}
	return out
}

func secretFindings(secrets []secretLike, r refs) []finding {
	var out []finding
	for _, s := range secrets {
		if !managedSecretTypes[s.Type] && !has(r.secrets, s.Namespace, s.Name) {
			out = append(out, newFinding("Secret", s.meta, "no pod, workload template, ServiceAccount or Ingress TLS block names it"))
		}
	}
	return out
}

func serviceAccountFindings(sas []saLike, r refs) []finding {
	var out []finding
	for _, sa := range sas {
		if sa.Name != "default" && !has(r.serviceAccounts, sa.Namespace, sa.Name) {
			out = append(out, newFinding("ServiceAccount", sa.meta, "no pod or workload template runs as it (its RoleBindings are dead weight too)"))
		}
	}
	return out
}
