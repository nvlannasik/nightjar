package write

import (
	"context"
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Node actions (spec 2026-11-04-node-ops-and-vm-agent-design, Part A). Cluster-scoped, so no
// namespace guardrail: a drain that skips namespaces is not a drain. What guards them instead:
// never the control plane, never the cluster's last schedulable node, and evictions only (the
// Eviction API honours PodDisruptionBudgets, so a protected pod comes back "blocked", not
// deleted). Every refusal runs before the first write: a refused action changes nothing.

type nodeObj struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Unschedulable bool `json:"unschedulable"`
		Taints        []struct {
			Effect string `json:"effect"`
		} `json:"taints"`
	} `json:"spec"`
	Status struct {
		Allocatable map[string]string `json:"allocatable"`
	} `json:"status"`
}

func (n nodeObj) isControlPlane() bool {
	_, cp := n.Metadata.Labels["node-role.kubernetes.io/control-plane"]
	_, master := n.Metadata.Labels["node-role.kubernetes.io/master"]
	return cp || master
}

func (n nodeObj) isSchedulable() bool {
	return !n.Spec.Unschedulable && !slices.ContainsFunc(n.Spec.Taints, func(t struct {
		Effect string `json:"effect"`
	}) bool {
		return t.Effect == "NoSchedule" || t.Effect == "NoExecute"
	})
}

func readNode(ctx context.Context, rc rest.Interface, node string) (nodeObj, error) {
	var n nodeObj
	err := send(ctx, at(rc.Get(), "api/v1", "", "nodes", node), &n)
	return n, err
}

// assertCanTakeOut is what cordon and drain share: the node exists, is not the control plane, and
// is not the last place pods can go. It returns the node and the other schedulable ones.
func assertCanTakeOut(ctx context.Context, rc rest.Interface, node string) (nodeObj, []nodeObj, error) {
	target, err := readNode(ctx, rc, node)
	if err != nil {
		return target, nil, err
	}
	if target.isControlPlane() {
		return target, nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("node `%s` is a control-plane node — taking it out of scheduling is not a remediation this agent makes", node)}
	}
	var list struct {
		Items []nodeObj `json:"items"`
	}
	if err := send(ctx, at(rc.Get(), "api/v1", "", "nodes", ""), &list); err != nil {
		return target, nil, err
	}
	var others []nodeObj
	for _, n := range list.Items {
		if n.Metadata.Name != node && n.isSchedulable() {
			others = append(others, n)
		}
	}
	if len(others) == 0 {
		return target, nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("node `%s` is the last schedulable node in this cluster — cordoning it leaves nowhere for pods to go", node)}
	}
	return target, others, nil
}

// patchNode sets spec.unschedulable with a strategic merge patch, as kubectl cordon does.
// DELIBERATE DEVIATION from TypeScript, which passed this object to client-node's patchNode with no
// content type, so it went out as application/json-patch+json; a JSON Patch must be an array and
// the apiserver always answers 400 "cannot unmarshal object" (confirmed with a server-side dry run
// on the live k3s, 2026-12-06). Matching that request would have no parity value.
func patchNode(ctx context.Context, rc rest.Interface, node string, unschedulable bool) error {
	body := map[string]any{"spec": map[string]any{"unschedulable": unschedulable}}
	return sendPatch(ctx, at(rc.Patch(types.StrategicMergePatchType), "api/v1", "", "nodes", node), body, false, nil)
}

type nodeResult struct {
	Action string `json:"action"`
	Node   string `json:"node"`
	DryRun bool   `json:"dryRun"`
	Result string `json:"result"`
}

// nodeTool is the shape cordon, uncordon and drain share: one required `node`, a dry run.
func (e env) nodeTool(name, verb string, fn func(ctx context.Context, rc rest.Interface, node string, dry bool) (any, error)) mcpserver.Tool {
	return mcpserver.Def(name, func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "node")
		if err := is.err(); err != nil {
			return nil, err
		}
		node, dry := a.Str("node"), dryOf(a)
		return e.run(fmt.Sprintf("Failed to %s node `%s`", verb, node), func(rc rest.Interface) (any, error) { return fn(ctx, rc, node, dry) })
	})
}

func (e env) cordon() mcpserver.Tool {
	return e.nodeTool("k8s_cordon", "cordon", func(ctx context.Context, rc rest.Interface, node string, dry bool) (any, error) {
		target, _, err := assertCanTakeOut(ctx, rc, node)
		if err != nil {
			return nil, err
		}
		if target.Spec.Unschedulable {
			return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("node `%s` is already cordoned", node)}
		}
		if !dry {
			if err := patchNode(ctx, rc, node, true); err != nil {
				return nil, err
			}
		}
		out := nodeResult{"cordon", node, dry, fmt.Sprintf("node `%s` cordoned — no new pods are scheduled there", node)}
		if dry {
			out.Result = fmt.Sprintf("validated — `%s` can be cordoned (nothing was changed)", node)
		}
		return out, nil
	})
}

func (e env) uncordon() mcpserver.Tool {
	return e.nodeTool("k8s_uncordon", "uncordon", func(ctx context.Context, rc rest.Interface, node string, dry bool) (any, error) {
		target, err := readNode(ctx, rc, node)
		if err != nil {
			return nil, err
		}
		if !target.Spec.Unschedulable {
			return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("node `%s` is already schedulable — there is nothing to uncordon", node)}
		}
		if !dry {
			if err := patchNode(ctx, rc, node, false); err != nil {
				return nil, err
			}
		}
		out := nodeResult{"uncordon", node, dry, fmt.Sprintf("node `%s` uncordoned — it takes new pods again", node)}
		if dry {
			out.Result = fmt.Sprintf("validated — `%s` can be uncordoned (nothing was changed)", node)
		}
		return out, nil
	})
}

// ---- required node selectors (a PV's node affinity) ----

type selectorReq struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values"`
}

type selectorTerm struct {
	MatchExpressions []selectorReq `json:"matchExpressions"`
	MatchFields      []selectorReq `json:"matchFields"`
}

func requirementHolds(r selectorReq, value *string) bool {
	switch r.Operator {
	case "In":
		return value != nil && slices.Contains(r.Values, *value)
	case "NotIn":
		return value == nil || !slices.Contains(r.Values, *value)
	case "Exists":
		return value != nil
	case "DoesNotExist":
		return value == nil
	case "Gt", "Lt":
		if value == nil || len(r.Values) == 0 { // values[0] of an empty list is Number(undefined): NaN
			return false
		}
		v, vok := jsNumber(*value, true)
		bound, bok := jsNumber(r.Values[0], true)
		if r.Operator == "Gt" {
			return vok && bok && v > bound
		}
		return vok && bok && v < bound
	}
	return false
}

// nodeMatchesTerms follows Kubernetes' required node-selector semantics: terms are ORed, the
// requirements inside a term are ANDed, and an empty term matches nothing. matchFields supports
// only metadata.name.
func nodeMatchesTerms(n nodeObj, terms []selectorTerm) bool {
	return slices.ContainsFunc(terms, func(t selectorTerm) bool {
		if len(t.MatchExpressions)+len(t.MatchFields) == 0 {
			return false
		}
		for _, r := range t.MatchExpressions {
			var v *string
			if x, ok := n.Metadata.Labels[r.Key]; ok {
				v = &x
			}
			if !requirementHolds(r, v) {
				return false
			}
		}
		for _, r := range t.MatchFields {
			var v *string
			if r.Key == "metadata.name" {
				v = &n.Metadata.Name
			}
			if !requirementHolds(r, v) {
				return false
			}
		}
		return true
	})
}
