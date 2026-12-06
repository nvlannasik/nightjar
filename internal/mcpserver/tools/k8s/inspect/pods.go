package inspect

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// perPodKeys are labels unique to one pod or one revision: every value contains the workload's
// name, so they are never a candidate.
var perPodKeys = []string{"pod-template-hash", "controller-revision-hash", "statefulset.kubernetes.io/pod-name", "apps.kubernetes.io/pod-index"}

// nameKeys name a workload, searched for a partial value even when the selector used another key.
var nameKeys = []string{"app", "app.kubernetes.io/name", "app.kubernetes.io/instance", "k8s-app"}

var selectorOp = regexp.MustCompile(`!?==?`)

// counter is a JavaScript Map<string, number>: it iterates in insertion order.
type counter struct {
	keys []string
	n    map[string]int
}

func (c *counter) add(k string) {
	if c.n == nil {
		c.n = map[string]int{}
	}
	if _, ok := c.n[k]; !ok {
		c.keys = append(c.keys, k)
	}
	c.n[k]++
}

func (c *counter) found(limit int) string {
	var parts []string
	for _, kv := range c.keys[:min(limit, len(c.keys))] {
		parts = append(parts, fmt.Sprintf("`%s` (%d pod(s))", kv, c.n[kv]))
	}
	return strings.Join(parts, ", ")
}

func sortedKeys(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }

// selectorMissNote is why a label selector matched no pod, for the one case worth an extra read:
// the value exists in the namespace under a DIFFERENT key. Live 2026-09-29: `app=checkout-gateway`
// came back `[]` twice in one investigation (the chart labels `app.kubernetes.io/name`) and the
// model read an empty list as "no pods", which then leaked into a remediation refusal. Same rule
// as the Loki and Prometheus empties: only on empty, and a failed probe returns the plain result.
func selectorMissNote(namespace, selector string, labelSets []map[string]string) string {
	if len(labelSets) == 0 {
		return fmt.Sprintf("no pod at all in namespace `%s` — the selector is not the problem.", namespace)
	}
	var terms [][2]string
	for _, t := range strings.Split(selector, ",") {
		if kv := selectorOp.Split(t, -1); len(kv) == 2 {
			terms = append(terms, [2]string{kv[0], kv[1]})
		}
	}
	hits := otherKeyHits(terms, labelSets)
	if len(hits.keys) > 0 {
		return fmt.Sprintf("no pod in `%s` matches `%s`, but pods there carry %s — use that as label_selector.", namespace, selector, hits.found(len(hits.keys)))
	}
	if p := partialMatches(terms, labelSets); len(p.keys) > 0 {
		more := ""
		if len(p.keys) > 8 {
			more = fmt.Sprintf(" and %d more", len(p.keys)-8)
		}
		tail := "It is a candidate, not a match — say which object it is before treating it as the one asked about."
		if len(p.keys) > 1 {
			tail = "The name is ambiguous — these are the candidates; ask which one is meant rather than reading them all."
		}
		return fmt.Sprintf("no pod in `%s` matches `%s` exactly, but %d label value(s) contain it: %s%s. %s", namespace, selector, len(p.keys), p.found(8), more, tail)
	}
	return fmt.Sprintf("no pod in `%s` matches `%s`, and no pod there carries that value under another key. %d pod(s) in the namespace; label keys in use: %s.",
		namespace, selector, len(labelSets), keysInUse(labelSets))
}

// otherKeyHits are the key=value pairs where the selector's value lives under a different key.
func otherKeyHits(terms [][2]string, labelSets []map[string]string) counter {
	var hits counter
	for _, t := range terms {
		for _, labels := range labelSets {
			for _, k := range sortedKeys(labels) {
				if labels[k] == strings.TrimSpace(t[1]) && k != strings.TrimSpace(t[0]) {
					hits.add(k + "=" + labels[k])
				}
			}
		}
	}
	return hits
}

func keysInUse(labelSets []map[string]string) string {
	set := map[string]string{}
	for _, l := range labelSets {
		for k := range l {
			set[k] = ""
		}
	}
	keys := sortedKeys(set)
	return strings.Join(keys[:min(8, len(keys))], ", ")
}

// partialMatches handles a name the person shortened: "logs for api" is `app=api`, and the pods are
// `app=api-gateway`, `app=payments-api`, `app=api-worker`. Bench C06, 2026-11-12: with only "no
// pod carries that value" to go on, a two-round mention answered without a single real name, once
// inventing pod names, once handing back a kubectl command. The values that CONTAIN it are the
// candidates.
func partialMatches(terms [][2]string, labelSets []map[string]string) counter {
	var partial counter
	for _, t := range terms {
		want := strings.ToLower(strings.TrimSpace(t[1]))
		if len(utf16.Encode([]rune(want))) < 2 {
			continue
		}
		key := strings.TrimSpace(t[0])
		for _, labels := range labelSets {
			for _, k := range sortedKeys(labels) {
				v := strings.ToLower(labels[k])
				if slices.Contains(perPodKeys, k) || v == want || !strings.Contains(v, want) {
					continue
				}
				if k == key || slices.Contains(nameKeys, k) {
					partial.add(k + "=" + labels[k])
				}
			}
		}
	}
	return partial
}

type podRow struct {
	Name      string            `json:"name,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Status    string            `json:"status,omitempty"`
	Ready     bool              `json:"ready"`
	Restarts  int32             `json:"restarts"`
	Node      string            `json:"node,omitempty"`
	Age       *mcpserver.JSTime `json:"age,omitempty"`
}

func shapePodRow(pod *corev1.Pod) podRow {
	r := podRow{Name: pod.Name, Namespace: pod.Namespace, Status: string(pod.Status.Phase), Node: pod.Spec.NodeName, Age: k8s.Age(pod.CreationTimestamp)}
	r.Ready = pod.Status.ContainerStatuses != nil // `?.every(...) ?? false`: an empty list is vacuously ready
	for _, c := range pod.Status.ContainerStatuses {
		r.Ready = r.Ready && c.Ready
		r.Restarts += c.RestartCount
	}
	return r
}

type noPodsMatched struct {
	Pods          []podRow `json:"pods"`
	NoPodsMatched bool     `json:"noPodsMatched"`
	Note          string   `json:"note"`
}

func podsTool(c *k8s.Clients, cfg mcpserver.Config) mcpserver.Tool {
	return k8s.DefNS(c, "k8s_list_pods", "Failed to list pods", k8s.Path("/api/v1", "pods"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		ns, selector := k8s.Namespace(a), a.Str("label_selector")
		opts := k8s.Limited(cfg)
		opts.LabelSelector = selector
		res, err := kc.CoreV1().Pods(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		if len(res.Items) == 0 && selector != "" {
			all, err := kc.CoreV1().Pods(ns).List(ctx, k8s.Limited(cfg))
			if err != nil {
				return []podRow{}, nil // the probe failed: the plain result
			}
			sets := k8s.MapItems(all.Items, func(p *corev1.Pod) map[string]string { return p.Labels })
			return noPodsMatched{[]podRow{}, true, selectorMissNote(ns, selector, sets)}, nil
		}
		return k8s.MapItems(res.Items, shapePodRow), nil
	})
}
