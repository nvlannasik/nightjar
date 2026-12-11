package gates

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// This file and probe.go are TS agent/remediation/replace-guard.ts: the last gate before a card that
// asks a human to replace a pod with an identical one. k8s_rollout_restart and k8s_delete_pod rebuild
// a pod FROM THE SAME SPEC, so they repair a process gone wrong and nothing that lives in the spec.
// The test is made on the pods themselves (k8s_list_pods). It fails OPEN on missing evidence.

// PodState is the fields of one k8s_list_pods entry this guard reads.
type PodState struct {
	Name  string
	Ready bool
	// Restarts is a JS number: kept as float64 so a fractional or huge count prints as JS would.
	Restarts float64
	// Status is the pod PHASE; Pending means no container has run yet.
	Status string
}

// ParsePods reads the k8s_list_pods payload. Tolerant on purpose: anything it cannot read comes back
// empty, and an empty list refuses nothing — this can only ever ADD a refusal.
func ParsePods(raw string) []PodState {
	start, end := strings.Index(raw, "["), strings.LastIndex(raw, "]")
	if start < 0 || end <= start {
		return nil
	}
	var items []any
	if json.Unmarshal([]byte(raw[start:end+1]), &items) != nil {
		return nil
	}
	var out []PodState
	for _, it := range items {
		o := obj(it)
		name, ok := o["name"].(string)
		if !ok {
			continue
		}
		p := PodState{Name: name, Ready: o["ready"] == true}
		p.Restarts, _ = o["restarts"].(float64)
		p.Status, _ = o["status"].(string)
		out = append(out, p)
	}
	return out
}

// isServing: a pod that has restarted does not count as serving. A CrashLoopBackOff pod is ready for
// part of every cycle, so `ready` alone depends on WHEN the pods were sampled (bench C03/B04).
func isServing(p PodState) bool { return p.Ready && p.Restarts == 0 }

func anyServing(pods []PodState) bool {
	for _, p := range pods {
		if isServing(p) {
			return true
		}
	}
	return false
}

func allPods(pods []PodState, f func(PodState) bool) bool {
	for _, p := range pods {
		if !f(p) {
			return false
		}
	}
	return true
}

// podsOf is the pods of one workload by name prefix. `payments` also prefixes `payments-api-…`; that
// over-match is the safe direction, since every rule that uses it refuses only when EVERY match looks broken.
func podsOf(pods []PodState, workload string) []PodState {
	var out []PodState
	for _, p := range pods {
		if strings.HasPrefix(p.Name, workload+"-") {
			out = append(out, p)
		}
	}
	return out
}

// replicaSetOf is the ReplicaSet a Deployment pod belongs to (`web-frontend-fc9b67d8f-9qhq4` ->
// `web-frontend-fc9b67d8f`), "" when the name is not that shape: EXACTLY two segments follow the workload.
func replicaSetOf(podName, workload string) string {
	parts := strings.Split(podName[len(workload)+1:], "-")
	if len(parts) != 2 {
		return ""
	}
	return workload + "-" + parts[0]
}

// siblingsOf is the other pods of the target's own template, ok=false for a bare pod no template made
// ("has no siblings" and "siblings cannot be identified" are different facts).
func siblingsOf(pods []PodState, pod string) ([]PodState, bool) {
	cut := strings.LastIndex(pod, "-")
	if cut <= 0 {
		return nil, false
	}
	prefix := pod[:cut+1]
	var out []PodState
	for _, p := range pods {
		if p.Name != pod && strings.HasPrefix(p.Name, prefix) {
			out = append(out, p)
		}
	}
	return out, true
}

// ReplacementActions are the two actions this guard applies to, sorted.
var ReplacementActions = []string{"k8s_delete_pod", "k8s_rollout_restart"}

func isReplacement(action string) bool {
	return action == "k8s_delete_pod" || action == "k8s_rollout_restart"
}

// ReplacementRefusal is why this proposal must not become a card, "" to let it through. Four rules:
// a delete with no healthy sibling; a restart after the kubelet already restarted every pod; a restart
// into a stuck rollout; and a restart where every pod is Running, never ready, never restarted.
func ReplacementRefusal(action string, params map[string]any, pods []PodState) string {
	if len(pods) == 0 {
		return ""
	}
	switch action {
	case "k8s_delete_pod":
		return deleteRefusal(str(params, "pod"), pods)
	case "k8s_rollout_restart":
		return restartRefusal(str(params, "name"), pods)
	}
	return ""
}

func deleteRefusal(pod string, pods []PodState) string {
	if pod == "" {
		return ""
	}
	siblings, ok := siblingsOf(pods, pod)
	if !ok || anyServing(siblings) {
		return ""
	}
	scope := " — this workload runs a single replica"
	if len(siblings) > 0 {
		scope = fmt.Sprintf(" — all %d pods are unready", len(siblings)+1)
	}
	return fmt.Sprintf("deleting `%s` would replace it with an identical pod from the same spec, and there is no "+
		"healthy sibling to show that a fresh one comes up any different%s. Whatever is wrong is wrong for every copy, "+
		"which puts it in the spec (config, image, limits, probe), and a delete does not change the spec.", pod, scope)
}

type replicaSetGroup struct {
	name string
	pods []PodState
}

// groupByReplicaSet keeps first-seen order, as a JS Map does.
func groupByReplicaSet(mine []PodState, workload string) []replicaSetGroup {
	var groups []replicaSetGroup
	for _, p := range mine {
		rs := replicaSetOf(p.Name, workload)
		if rs == "" {
			continue
		}
		i := 0
		for i < len(groups) && groups[i].name != rs {
			i++
		}
		if i == len(groups) {
			groups = append(groups, replicaSetGroup{name: rs})
		}
		groups[i].pods = append(groups[i].pods, p)
	}
	return groups
}

// stuckRollout refuses a restart while one ReplicaSet has no serving pod and another does (bench A09).
// It runs BEFORE the "no pod is ready" rules: here the old ReplicaSet IS ready and would let them all through.
func stuckRollout(name string, mine []PodState) string {
	groups := groupByReplicaSet(mine, name)
	if len(groups) < 2 {
		return ""
	}
	var stalled, serving []replicaSetGroup
	for _, g := range groups {
		if anyServing(g.pods) {
			serving = append(serving, g)
		} else {
			stalled = append(stalled, g)
		}
	}
	if len(stalled) == 0 || len(serving) == 0 {
		return ""
	}
	bad := stalled[0]
	return fmt.Sprintf("a rollout of `%s` is in flight and stuck: all %d pod(s) of ReplicaSet "+
		"`%s` are unready while `%s` still serves traffic. A rolling restart "+
		"re-applies the same spec `%s` is already running, so its pods stop in exactly the "+
		"same place — and it would roll the ReplicaSet currently carrying the traffic. What is wrong "+
		"is in the spec the new ReplicaSet was built from (image, config, limits, probe); change that, "+
		"or put back the image the serving ReplicaSet runs.", name, len(bad.pods), bad.name, serving[0].name, bad.name)
}

func restartRefusal(name string, pods []PodState) string {
	if name == "" {
		return ""
	}
	mine := podsOf(pods, name)
	if len(mine) == 0 {
		return ""
	}
	if r := stuckRollout(name, mine); r != "" {
		return r
	}
	if anyServing(mine) {
		return ""
	}
	if allPods(mine, func(p PodState) bool { return p.Restarts > 0 }) {
		return alreadyRestarted(name, mine)
	}
	if allPods(mine, func(p PodState) bool { return p.Status == "Running" && p.Restarts == 0 }) {
		return fmt.Sprintf("all %d pod(s) of `%s` are Running with zero restarts and not one is ready. "+
			"The containers started and have never been killed, so what is failing is the readiness check "+
			"itself — a probe path, a port, or a dependency the app waits on. A rolling restart builds "+
			"identical pods that run the same probe against the same image and config, and they stop in "+
			"exactly the same place. If instead this workload WAS serving and stopped, that is a wedge and "+
			"a restart is the right call — but nothing in the pod list shows it, so say so explicitly.", len(mine), name)
	}
	if allPods(mine, func(p PodState) bool { return p.Status != "Running" && p.Status != "" }) {
		var phases []string
		for _, p := range mine {
			if !contains(phases, p.Status) {
				phases = append(phases, p.Status)
			}
		}
		return fmt.Sprintf("a rolling restart replaces these pods with identical ones, and not one of the %d "+
			"pod(s) of `%s` has reached Running — they are %s. A pod that never started "+
			"failed before its process did: it could not pull its image, schedule, or mount its volume, and "+
			"all of those live in the spec. A fresh pod stops in exactly the same place.", len(mine), name, strings.Join(phases, "/"))
	}
	return ""
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// alreadyRestarted is worded from the pods as read: a restarted pod can read ready (it recovered, or a
// crash loop was sampled between crashes), and this sentence goes into the thread's memory.
func alreadyRestarted(name string, mine []PodState) string {
	var restarts float64
	ready := 0
	for _, p := range mine {
		restarts += p.Restarts
		if p.Ready {
			ready++
		}
	}
	head := fmt.Sprintf("a rolling restart rebuilds these pods from the same spec, and the kubelet has already done "+
		"that %s time(s) — ", jsstr.NumberString(restarts))
	if ready == 0 {
		return head + fmt.Sprintf("all %d pod(s) of `%s` are still unready. The fault survives a fresh identical "+
			"pod, so it is in the spec (config, image, limits, probe) and a restart cannot reach it.", len(mine), name)
	}
	return head + fmt.Sprintf("%d of %d pod(s) of `%s` read as ready now, which a recovered pod and a "+
		"crash loop between crashes both show. Either way a restart repeats what already ran: it repairs "+
		"nothing on a recovered pod, and a crash loop's fault is in the spec (config, image, limits, probe).", ready, len(mine), name)
}
