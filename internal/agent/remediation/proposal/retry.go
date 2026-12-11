package proposal

import (
	"context"
	"regexp"

	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// required is what the schemas demand, in prose, one entry per action Parse accepts. Restating it beats
// "your JSON was invalid": the model cannot see the validation error, and the field it left out is the
// whole failure. It is the ONLY list of actions in this half: DeclaredAction reads its keys.
var required = map[string]string{
	"k8s_rollout_restart": "namespace, workload, kind",
	"k8s_set_image":       "namespace, workload, kind, and image as a full registry/repo:tag",
	"k8s_scale": "namespace, workload, kind, and replicas as an integer. Zero is accepted by the schema but means the QUARANTINE, and only for a workload the context lists under `idleWorkloads` — " +
		"for an under-capacity scale, give a modest non-zero count",
	"k8s_set_resources": `namespace, workload, kind, and AT LEAST ONE of cpu_request / memory_request / cpu_limit / memory_limit carrying a real Kubernetes quantity ("250m", "512Mi") — ` +
		`naming the action while leaving every value unset is what failed. The CURRENT request or limit is in the context above: for a Pending pod the scheduler could not fit, ` +
		`propose a value BELOW it; for an OOMKill, a limit ABOVE it`,
	"k8s_delete_pod": "namespace and pod, the exact pod name including its hash suffix",
	"k8s_delete_orphan": "namespace, name, and kind as one of configmap / service / serviceaccount / deployment / statefulset. " +
		"The object must appear in a `k8s_find_unused_resources` result's `orphanKeys` as `namespace/kind/name` — there is no delete for a secret or a PVC",
	"vm_restart_service": "host — the VM's name — and unit, one of the units the context lists for that VM",
	"k8s_cordon":         "node — the exact node name from the context",
	"k8s_uncordon":       "node — the exact node name from the context",
	"k8s_drain":          "node — the exact node name from the context",
	"k8s_rollout_undo": `namespace, workload, kind "deployment", and to_revision as an integer — the revision just BEFORE the change the investigation names as the cause ` +
		`(the [CHANGE TIMELINE] lists each rollout's revision)`,
}

var declared = regexp.MustCompile(jsstr.CaseFoldASCII(`"action"[` + jsstr.SpaceClass + `]*:[` + jsstr.SpaceClass + `]*"([a-z0-9_]+)"`))

// DeclaredAction is the action the model NAMED, whether or not the rest of the object validated; "" when it
// named none, or one that is not whitelisted.
func DeclaredAction(text string) string {
	if m := declared.FindStringSubmatch(text); m != nil {
		if _, ok := required[m[1]]; ok {
			return m[1]
		}
	}
	return ""
}

// RetryNotice is the one re-ask for an answer that did not parse. Not a correction: six of sixteen
// benchmark cases END in a correct null, and a re-ask that reads as "you were wrong" buys A03 by losing those.
func RetryNotice(raw string) string {
	if action := DeclaredAction(raw); action != "" {
		return "RETRY. Your previous answer named `" + action + "` but left its fields unusable, so it was " +
			"discarded and nobody saw it. " + action + " needs: " + required[action] + ". Emit that JSON again with " +
			"every field set from the context above. If the context does not give you those values, answer " +
			`{"action": null} instead — a named action with no values is the one answer that helps nobody.`
	}
	return "RETRY — a check, not a correction. Your previous answer proposed no action. That is frequently " +
		"the right answer: a missing config key, a wrong Service selector, a bad RBAC rule and an absent " +
		"pull secret are real faults none of the seven actions repairs, and answering {\"action\": null} " +
		"again is a correct outcome of this check. Before you do, re-read the Recommended Actions in the " +
		"context. If they name a concrete change one of the seven actions performs — an image tag that was " +
		"running before this rollout, a resource value, a replica count — emit that action now with the " +
		"values taken from the context. Decide from the context; never invent a value to have something to say."
}

// Refusal is a gate's verdict on a proposal: which gate, and the sentence it would show a human.
type Refusal struct{ Gate, Reason string }

// RefusalNotice is the re-ask after a gate refused a proposal. The refusal text is already written for a
// human, and it is exactly the fact the model was missing, so it goes back verbatim.
func RefusalNotice(p gates.Proposal, r Refusal) string {
	return "Your previous answer proposed " + p.Summary + ". It was refused before reaching a human, for this reason:\n" + r.Reason + "\n" +
		"Answer again with ONE proposal that addresses what the refusal says — when the fault lives in the spec (an image " +
		"tag that does not exist, a wrong value), the fix is changing that value to one the context shows working, not " +
		`restarting or deleting pods — or {"action": null} if nothing on the list fits. Never propose the refused action again.`
}

// WithRetry is proposeWithRetry: the proposal call. ask is the caller's one LLM round-trip returning plain
// text (the agent routes it through the light chain and records usage; the benchmark does not).
//
// Up to three asks, each for a different failure: an answer that does not parse gets one re-ask
// (RetryNotice); a parsed answer a gate refuses gets one re-ask carrying the refusal (RefusalNotice).
// refuse is the gate chain itself, the same function for production and replay, and it judges the second
// answer too, so a re-ask can never smuggle a proposal past a gate; nil means no gate. raw is the text of
// every attempt when it still fails: the sequence is the diagnosis. refused is the reason a human is owed
// when a refusal ended the run.
func WithRetry(ctx context.Context, labels map[string]string, rca string,
	ask func(ctx context.Context, prompt string) (string, error),
	refuse func(ctx context.Context, p gates.Proposal) *Refusal) (p *gates.Proposal, raw, refused string, err error) {
	prompt := BuildPrompt(labels, rca)
	first, err := ask(ctx, prompt)
	if err != nil {
		return nil, "", "", err
	}
	p, raw = Parse(first), first
	if p == nil {
		second, err := ask(ctx, prompt+"\n\n"+RetryNotice(first))
		if err != nil {
			return nil, "", "", err
		}
		if p = Parse(second); p == nil {
			return nil, first + "\n[retry] " + second, "", nil
		}
		raw = second
	}
	if refuse == nil {
		return p, raw, "", nil
	}
	r := refuse(ctx, *p)
	if r == nil {
		return p, raw, "", nil
	}
	again, err := ask(ctx, prompt+"\n\n"+RefusalNotice(*p, *r))
	if err != nil {
		return nil, "", "", err
	}
	trail := raw + "\n[" + r.Gate + " refused] " + r.Reason + "\n[re-ask] " + again
	revised := Parse(again)
	if revised == nil {
		// Declining after being told why is a legitimate answer; the FIRST refusal is the one a human is owed.
		return nil, trail, r.Reason, nil
	}
	if second := refuse(ctx, *revised); second != nil {
		return nil, trail + "\n[" + second.Gate + " refused] " + second.Reason, second.Reason, nil
	}
	return revised, trail, "", nil
}
