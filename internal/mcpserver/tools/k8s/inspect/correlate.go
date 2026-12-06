package inspect

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// "Eight pods are broken: do they share a cause?" (correlate.ts). The alert side already groups;
// what was missing is what the members of that group have IN COMMON. The high-value output is not
// `shared` (pods of one Deployment share almost everything) but `uniqueToBroken`: what the
// failing set shares that the HEALTHY pods in the same namespace do NOT.

const correlateCap = 40

var nsRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

type factSet map[string]struct{}

type podFacts struct {
	name   string
	facts  factSet
	reason string
}

// reasonCounts is a JavaScript Map printed as an object: keys in insertion order.
type reasonCounts struct {
	keys []string
	n    map[string]int
}

func (r *reasonCounts) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range r.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := response.Marshal(k)
		fmt.Fprintf(&b, "%s:%d", kb, r.n[k])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

type brokenSet struct {
	Count int      `json:"count"`
	Pods  []string `json:"pods"`
}

type correlation struct {
	Broken            brokenSet     `json:"broken"`
	HealthyCompared   int           `json:"healthyCompared"`
	Reasons           *reasonCounts `json:"reasons"`
	UniqueToBroken    []string      `json:"uniqueToBroken"`
	SharedWithHealthy []string      `json:"sharedWithHealthy"`
	VaryingFields     []string      `json:"varyingFields"`
	Verdict           string        `json:"verdict"`
}

// podReasonOf: same convention as k8s_cluster_health, readiness not phase, and the first
// container that has a reason other than Completed.
func podReasonOf(p *corev1.Pod) string {
	for _, c := range p.Status.ContainerStatuses {
		r := ""
		switch {
		case c.State.Waiting != nil && c.State.Waiting.Reason != "":
			r = c.State.Waiting.Reason
		case c.State.Terminated != nil && c.State.Terminated.Reason != "":
			r = c.State.Terminated.Reason
		case c.LastTerminationState.Terminated != nil:
			r = c.LastTerminationState.Terminated.Reason
		}
		if r != "" && r != "Completed" {
			return r
		}
	}
	return ""
}

// factsOf is one pod flattened into comparable `kind=value` facts. Strings, so comparison is set
// algebra. Env VARIABLE names, not values: a value can be a credential, and the name is what
// identifies the shared input anyway.
func factsOf(p *corev1.Pod) factSet {
	f := factSet{}
	add := func(kind, v string) {
		if v != "" {
			f[kind+"="+v] = struct{}{}
		}
	}
	refs := k8s.RefsOfSpec(p.Spec)
	add("node", p.Spec.NodeName)
	add("serviceAccount", refs.ServiceAccount)
	for kind, set := range map[string]map[string]struct{}{"configMap": refs.ConfigMaps, "secret": refs.Secrets, "pvc": refs.PVCs} {
		for n := range set {
			add(kind, n)
		}
	}
	for _, c := range k8s.ContainersOf(p.Spec) {
		add("image", c.Image)
		for _, e := range c.Env {
			add("env", e.Name)
		}
	}
	if len(p.OwnerReferences) > 0 { // the controller, not the ReplicaSet hash: "same Deployment" is the useful statement
		add("ownerKind", p.OwnerReferences[0].Kind)
	}
	return f
}

func intersect(sets []podFacts) factSet {
	out := factSet{}
	if len(sets) == 0 {
		return out
	}
	for v := range sets[0].facts {
		if !slices.ContainsFunc(sets[1:], func(s podFacts) bool { _, ok := s.facts[v]; return !ok }) {
			out[v] = struct{}{}
		}
	}
	return out
}

func sortedCapped(s []string) []string {
	sort.Strings(s)
	return s[:min(correlateCap, len(s))]
}

func correlate(broken, healthy []podFacts) correlation {
	shared := intersect(broken)
	// A fact held by ANY healthy pod cannot explain why the broken ones are broken.
	healthyFacts := factSet{}
	for _, h := range healthy {
		for v := range h.facts {
			healthyFacts[v] = struct{}{}
		}
	}
	unique, sharedWithHealthy := []string{}, []string{}
	for v := range shared {
		if _, ok := healthyFacts[v]; ok {
			sharedWithHealthy = append(sharedWithHealthy, v)
		} else {
			unique = append(unique, v)
		}
	}
	varying := map[string]bool{}
	reasons := &reasonCounts{n: map[string]int{}}
	pods := []string{}
	for _, b := range broken {
		pods = append(pods, b.name)
		for v := range b.facts {
			if _, ok := shared[v]; !ok { // facts that vary INSIDE the broken set: the fields worth ruling out
				varying[strings.SplitN(v, "=", 2)[0]] = true
			}
		}
		r := cmpOr(b.reason, "unknown")
		if _, ok := reasons.n[r]; !ok {
			reasons.keys = append(reasons.keys, r)
		}
		reasons.n[r]++
	}
	vf := make([]string, 0, len(varying))
	for k := range varying {
		vf = append(vf, k)
	}
	sort.Strings(vf)
	out := correlation{
		Broken:            brokenSet{len(broken), pods[:min(correlateCap, len(pods))]},
		HealthyCompared:   len(healthy),
		Reasons:           reasons,
		SharedWithHealthy: sortedCapped(sharedWithHealthy),
		VaryingFields:     vf,
		Verdict:           verdict(len(broken), len(healthy), len(unique)),
	}
	sort.Strings(unique)
	out.UniqueToBroken = []string{}
	if len(healthy) > 0 {
		out.UniqueToBroken = unique[:min(correlateCap, len(unique))]
	}
	return out
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func verdict(broken, healthy, unique int) string {
	switch {
	case broken < 2:
		return "Fewer than two broken pods — there is nothing to correlate. Investigate this one directly."
	case healthy == 0:
		return fmt.Sprintf("%d broken pods and NO healthy pod in this namespace to compare against, so nothing can be singled out — with no control group every shared attribute looks unique. Treat the shared list as context only, or widen the comparison.", broken)
	case unique > 0:
		return fmt.Sprintf("%d broken pods share %d attribute(s) that NO healthy pod in this namespace has. That is where a single shared cause would live — confirm it with a tool call before naming it as the root cause.", broken, unique)
	}
	return fmt.Sprintf("%d broken pods share nothing that healthy pods do not also have. A single shared cause is unlikely — treat these as separate faults, or look outside the pod spec (node pressure, an upstream dependency, a recent deploy).", broken)
}

// splitPods is the broken pods (the named ones, else every not-ready one) and the healthy
// (ready) rest.
func splitPods(all []corev1.Pod, named []string) (broken, healthy []podFacts) {
	wanted := map[string]bool{}
	for _, n := range named {
		wanted[n] = true
	}
	for i := range all {
		p := &all[i]
		name := cmpOr(p.Name, "?")
		isBroken := p.Status.Phase != corev1.PodSucceeded && !podReady(p)
		if len(named) > 0 {
			isBroken = wanted[p.Name]
		}
		switch {
		case isBroken:
			broken = append(broken, podFacts{name, factsOf(p), podReasonOf(p)})
		case podReady(p):
			healthy = append(healthy, podFacts{name: name, facts: factsOf(p)})
		}
	}
	return broken, healthy
}

func correlateTool(c *k8s.Clients) mcpserver.Tool {
	return k8s.Def(c, "k8s_correlate_pods", "Failed to correlate pods", func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		ns := a.Str("namespace")
		if !nsRe.MatchString(ns) {
			return nil, &mcpserver.ValidationError{Msg: "namespace: Invalid string: must match pattern " + nsRe.String()}
		}
		names := a.Strings("pods")
		for i, n := range names {
			if n == "" {
				return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("pods.%d: Too small: expected string to have >=1 characters", i)}
			}
		}
		res, err := kc.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: a.Str("label_selector")})
		if err != nil {
			return nil, err
		}
		broken, healthy := splitPods(res.Items, names)
		return correlate(broken, healthy), nil
	})
}
