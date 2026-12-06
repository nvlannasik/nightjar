package capacity

import (
	"context"
	"strings"

	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type scanScope struct {
	namespace string
	system    bool // include kube-* namespaces
}

func (s scanScope) has(ns string) bool {
	switch {
	case ns == "":
		return false
	case s.namespace != "":
		return ns == s.namespace
	}
	return s.system || !strings.HasPrefix(ns, "kube-")
}

func filtered[T any](items []T, sc scanScope, ns func(T) string) []T {
	var out []T
	for _, i := range items {
		if sc.has(ns(i)) {
			out = append(out, i)
		}
	}
	return out
}

// metaOf is the snapshot entry of an object: the controlling owner ("Certificate/api-tls") and who
// declared it, which decides what to DO about a finding (a Flux/Helm object is removed by a PR and
// is probably a false positive; an undeclared one is the only genuine orphan).
func metaOf(m objMeta) meta {
	owner := ""
	if len(m.OwnerReferences) > 0 && m.OwnerReferences[0].Kind != "" {
		owner = m.OwnerReferences[0].Kind + "/" + m.OwnerReferences[0].Name
	}
	p := k8s.ProvenanceOf(m.Labels, m.Annotations, m.CreationTimestamp)
	return meta{Namespace: m.Namespace, Name: m.Name, Owner: owner, ManagedBy: p.ManagedBy, CreatedAt: p.CreatedAt}
}

func names(refs []nameRef) []string {
	out := []string{}
	for _, r := range refs {
		if r.Name != "" {
			out = append(out, r.Name)
		}
	}
	return out
}

func replicasOf(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// buildSnapshot applies the scope. Reference sources are filtered with everything else: within scope
// every template must be seen or the index lies.
func buildSnapshot(o *cluster, sc scanScope) (snapshot, int) {
	var s snapshot
	namespaces := map[string]bool{}
	spec := func(ns string, p podSpecAt) { namespaces[ns] = true; s.podSpecs = append(s.podSpecs, p) }
	for _, p := range filtered(o.pods.items, sc, func(p podObj) string { return p.Metadata.Namespace }) {
		spec(p.Metadata.Namespace, podSpecAt{p.Metadata.Namespace, p.Spec})
	}
	templates := func(kind string, items []templated, daemon bool) {
		for _, t := range filtered(items, sc, func(t templated) string { return t.Metadata.Namespace }) {
			spec(t.Metadata.Namespace, podSpecAt{t.Metadata.Namespace, t.Spec.Template.Spec})
			if kind == "" {
				continue
			}
			r := t.Spec.Replicas
			if daemon {
				r = t.Status.DesiredNumberScheduled
			}
			s.workloads = append(s.workloads, workloadLike{meta: metaOf(t.Metadata), Kind: kind, Replicas: replicasOf(r)})
		}
	}
	templates("Deployment", o.deploys.items, false)
	templates("StatefulSet", o.sets.items, false)
	templates("DaemonSet", o.daemons.items, true)
	templates("", o.jobs.items, false)
	for _, c := range filtered(o.cronjobs.items, sc, func(c cronObj) string { return c.Metadata.Namespace }) {
		spec(c.Metadata.Namespace, podSpecAt{c.Metadata.Namespace, c.Spec.JobTemplate.Spec.Template.Spec})
	}
	s.fill(o, sc)
	for _, c := range s.configMaps {
		namespaces[c.Namespace] = true
	}
	return s, len(namespaces)
}

func (s *snapshot) fill(o *cluster, sc scanScope) {
	addresses := map[string]int{}
	for _, e := range o.eps.items { // every Endpoints, in scope or not: only looked up by Service
		n := 0
		for _, sub := range e.Subsets {
			n += len(sub.Addresses) + len(sub.NotReadyAddresses)
		}
		addresses[key(e.Metadata.Namespace, e.Metadata.Name)] = n
	}
	for _, i := range filtered(o.ingresses.items, sc, func(i ingObj) string { return i.Metadata.Namespace }) {
		for _, t := range i.Spec.TLS {
			if t.SecretName != "" {
				s.ingressSecrets = append(s.ingressSecrets, key(i.Metadata.Namespace, t.SecretName))
			}
		}
	}
	for _, c := range filtered(o.cms.items, sc, func(c cmObj) string { return c.Metadata.Namespace }) {
		s.configMaps = append(s.configMaps, metaOf(c.Metadata))
	}
	for _, x := range filtered(o.secrets.items, sc, func(x secretObj) string { return x.Metadata.Namespace }) {
		s.secrets = append(s.secrets, secretLike{meta: metaOf(x.Metadata), Type: x.Type})
	}
	for _, p := range filtered(o.pvcs.items, sc, func(p pvcObj) string { return p.Metadata.Namespace }) {
		capacity := p.Status.Capacity["storage"]
		if capacity == "" {
			capacity = p.Spec.Resources.Requests["storage"]
		}
		s.pvcs = append(s.pvcs, pvcLike{meta: metaOf(p.Metadata), Phase: p.Status.Phase, Capacity: capacity})
	}
	for _, x := range filtered(o.sas.items, sc, func(x saObj) string { return x.Metadata.Namespace }) {
		s.serviceAccounts = append(s.serviceAccounts, saLike{meta: metaOf(x.Metadata), Secrets: names(x.Secrets), ImagePullSecrets: names(x.ImagePullSecrets)})
	}
	for _, x := range filtered(o.svcs.items, sc, func(x svcObj) string { return x.Metadata.Namespace }) {
		s.services = append(s.services, serviceLike{meta: metaOf(x.Metadata), Type: x.Spec.Type, Addresses: addresses[key(x.Metadata.Namespace, x.Metadata.Name)]})
	}
}

func unusedTool(c *k8s.Clients) mcpserver.Tool {
	return k8s.Def(c, "k8s_find_unused_resources", "Failed to scan for unused resources", func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		ns, err := k8s.Optional(a, "namespace", nsRe)
		if err != nil {
			return nil, err
		}
		system, _ := a.Bool("include_system_namespaces")
		cross := true
		if v, ok := a.Bool("cross_check_crds"); ok {
			cross = v
		}
		o, err := readCluster(ctx, kc)
		if err != nil {
			return nil, err
		}
		snap, namespaces := buildSnapshot(o, scanScope{namespace: ns, system: system})
		findings := collectFindings(snap)
		cc, err := crossCheckOf(ctx, kc, findings, cross)
		if err != nil {
			return nil, err
		}
		return assembleUnused(findings, assembleOpts{namespaces: namespaces, complete: o.complete(), checked: checkedOf(snap), crossCheck: cc}), nil
	})
}

// crossCheckOf scans custom resources for only what SURVIVED the native scan and the ownerReference
// filter. In a healthy cluster that set is empty and the whole CRD pass is skipped: the expensive
// half runs only when there is something to disprove.
func crossCheckOf(ctx context.Context, kc kubernetes.Interface, findings []finding, on bool) (*crossCheck, error) {
	if !on {
		return &crossCheck{mentions: map[string]string{}}, nil
	}
	wanted := map[string]set{}
	for _, f := range findings {
		if f.ownerSuppressed != "" || !referenceable[f.Kind] {
			continue
		}
		if wanted[f.Namespace] == nil {
			wanted[f.Namespace] = set{}
		}
		wanted[f.Namespace][f.Name] = struct{}{}
	}
	if len(wanted) == 0 {
		// Nothing to disprove, but the caller still needs to know the cross-check was ON.
		return &crossCheck{enabled: true, mentions: map[string]string{}}, nil
	}
	return crossCheckCustomResources(ctx, kc, wanted)
}
