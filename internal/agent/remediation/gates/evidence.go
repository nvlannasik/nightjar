package gates

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// This file and fault.go are TS agent/remediation/evidence-refusals.ts. `observed` is the thread's
// tool output (already lowercased by the caller where TS lowercases it), nil when the run has no
// conversation to read at all.

// paramOr is `String(toolParams[key] ?? fallback)`.
func paramOr(p Proposal, key, fallback string) string {
	if v, ok := p.ToolParams[key]; ok && v != nil {
		return jsString(v)
	}
	return fallback
}

// QuarantineRefusal is the idle-evidence test for a scale-to-zero. It fails CLOSED: no conversation, or
// no `k8s_recommend_resources` result in this thread listing the workload under `idleWorkloads`, is no
// card. One exact substring (`IdleWorkload.key`), so a truncated result fails the match — the safe
// direction, costing a re-run rather than an outage.
func QuarantineRefusal(p Proposal, observed *string) string {
	if !p.Quarantine {
		return ""
	}
	target := p.Namespace + "/" + p.Name
	if observed == nil {
		return fmt.Sprintf("Scaling `%s` to zero needs an idle measurement, and this run has no conversation to read one from.", target)
	}
	key := jsLower(p.Namespace + "/" + paramOr(p, "kind", "deployment") + "/" + p.Name)
	if strings.Contains(*observed, key) {
		return ""
	}
	return fmt.Sprintf("Scaling `%s` to zero is refused: no `k8s_recommend_resources` result in this thread "+
		"lists it under `idleWorkloads`. Run it with `window: \"24h\"` first — a workload that has not been "+
		"measured idle is a workload nobody has checked, and taking it offline on a hunch is an outage.", target)
}

// OrphanDeleteRefusal demands that a `k8s_find_unused_resources` run in this thread put this exact
// object in `orphanKeys` (what nothing declares), not merely in its findings. Same fail-closed rule as
// QuarantineRefusal. It is about GROUNDING; the MCP server re-reads the live object at execution time.
func OrphanDeleteRefusal(p Proposal, observed *string) string {
	if p.Action != "k8s_delete_orphan" {
		return ""
	}
	target := p.Namespace + "/" + p.Name
	if observed == nil {
		return fmt.Sprintf("Deleting `%s` needs an unused-resource scan to have flagged it, and this run has no conversation to read one from.", target)
	}
	key := jsLower(p.Namespace + "/" + paramOr(p, "kind", "") + "/" + p.Name)
	if strings.Contains(*observed, key) {
		return ""
	}
	return fmt.Sprintf("Deleting `%s` is refused: no `k8s_find_unused_resources` result in this thread lists it under "+
		"`orphanKeys`. Run the scan on that namespace first. If it IS in the findings but not in `orphanKeys`, "+
		"something declares it — Flux or Helm — and the cluster is not where it gets removed.", target)
}

// templateHash is Kubernetes' pod-template-hash alphabet (no vowels, no 0, 1 or 3).
var templateHash = regexp.MustCompile(`-([bcdfghjklmnpqrstvwxz2456789]{6,10})$`)

// replicaSetAsDeployment catches a ReplicaSet's name given as a Deployment's (A01, 2026-09-28): its
// pods are its name plus FIVE characters, while a Deployment's carry the template hash first.
func replicaSetAsDeployment(p Proposal, name, observed string) string {
	if jsLower(paramOr(p, "kind", "deployment")) != "deployment" {
		return ""
	}
	hash := templateHash.FindStringSubmatch(name)
	if hash == nil {
		return ""
	}
	if !regexp.MustCompile(regexp.QuoteMeta(name) + `-[a-z0-9]{5}(?:$|[^a-z0-9])`).MatchString(observed) {
		return ""
	}
	r := []rune(p.Name)
	deployment := string(r[:max(0, len(r)-len(hash[0]))])
	return fmt.Sprintf("`%s/%s` is a ReplicaSet, not a Deployment: its pods are named "+
		"`%s-xxxxx`, and `-%s` is the pod template's hash. The Deployment is "+
		"`%s/%s` — a change aimed at the ReplicaSet's name finds nothing to patch.", p.Namespace, p.Name, p.Name, hash[1], p.Namespace, deployment)
}

// UngroundedTargetRefusal is a card for a workload nothing ever saw. Grounded means the workload's name
// appears in this thread's tool output, or in the alert labels that named the subject. A target named
// after its own namespace is in every result as the NAMESPACE (bench C01), so only a workload-shaped
// sighting counts there. Fails open on a run with no thread at all.
func UngroundedTargetRefusal(p Proposal, observed *string, labels map[string]string) string {
	if observed == nil {
		return ""
	}
	name := jsLower(p.Name)
	if name == "" {
		return ""
	}
	low := jsLower(*observed)
	if r := replicaSetAsDeployment(p, name, low); r != "" {
		return r
	}
	if name == jsLower(p.Namespace) {
		n := regexp.QuoteMeta(name)
		asWorkload := regexp.MustCompile(jsstr.CaseFoldASCII(`"name"` + space + `*:` + space + `*"` + n + `"|(?:^|[^a-zA-Z0-9-])` + n + `-[a-zA-Z0-9]`))
		if asWorkload.MatchString(*observed) {
			return ""
		}
		for k, v := range labels {
			if k != "namespace" && strings.Contains(jsLower(v), name) {
				return ""
			}
		}
	} else {
		if strings.Contains(low, name) {
			return ""
		}
		for _, v := range labels {
			if strings.Contains(jsLower(v), name) {
				return ""
			}
		}
	}
	return fmt.Sprintf("`%s/%s` appears in no tool result from this investigation and in "+
		"no alert label, so the target was written rather than found. Name a workload that showed up in what "+
		"you actually read — if the request named something ambiguous, list the candidates and ask which one.", p.Namespace, p.Name)
}

var offerObjectRE = regexp.MustCompile("`([^`\\n]*/[^`\\n]*)`")

// OfferMismatchRefusal is a proposal that wandered off its own `[OFFER]` (bench C09). Only when the offer
// names an object: an offer is free text otherwise. An image reference in the same line has slashes too
// (live 2026-11-03), and carries a tag, digest or registry host, so those are skipped.
func OfferMismatchRefusal(p Proposal, offer string) string {
	if offer == "" {
		return ""
	}
	named, found := "", false
	for _, m := range offerObjectRE.FindAllStringSubmatch(offer, -1) {
		t := m[1]
		if !strings.ContainsAny(t, ":@") && !strings.Contains(strings.SplitN(t, "/", 2)[0], ".") {
			named, found = t, true
			break
		}
	}
	if !found {
		return ""
	}
	target := ""
	for _, s := range strings.Split(jsLower(named), "/") {
		if s != "" {
			target = s
		}
	}
	if target == "" || target == jsLower(p.Name) {
		return ""
	}
	return fmt.Sprintf("the card would act on `%s/%s`, but what was offered and agreed to "+
		"was `%s`. Propose the object that was actually discussed, or say why it is the wrong one — a "+
		"human approving \"yes\" is approving the thing they were shown.", p.Namespace, p.Name, named)
}
