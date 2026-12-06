package write

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/capacity"
)

// Drain, after the cluster moved from Longhorn to local-path (2026-11-10), refuses two more things,
// both before the cordon:
//   - A pod whose volume exists only on this node is NOT evicted. A local-path PV carries node
//     affinity to one hostname, so an evicted Postgres sits Pending until the node is uncordoned,
//     longer down than leaving it. Its PDB does not help: a single-replica PDB allows one disruption.
//   - A drain whose pods cannot fit elsewhere. "Not the last schedulable node" says nothing about
//     whether 26 pods fit on the other two.

type capacityPair struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

type drainResult struct {
	Action   string      `json:"action"`
	Node     string      `json:"node"`
	DryRun   bool        `json:"dryRun"`
	Evicted  []string    `json:"evicted"`
	Blocked  []string    `json:"blocked"`
	Pinned   []pinnedPod `json:"pinned"`
	Skipped  []string    `json:"skipped"`
	Capacity struct {
		Moving capacityPair `json:"moving"`
		Free   capacityPair `json:"free"`
	} `json:"capacity"`
	Result string `json:"result"`
}

// readScan lists every pod and every PersistentVolume. Both requests are always sent, pods first,
// and the first failure is the answer: TypeScript issued them together. Free room is computed from
// every pod in the cluster, so a partial listing would overstate it and is refused.
func (e env) readScan(ctx context.Context, rc rest.Interface, node string) ([]podObj, []pvObj, error) {
	pods, complete, podErr := capacity.ListAll[podObj](ctx, e.c.Kube, "/api/v1/pods")
	var pvs struct {
		Items []pvObj `json:"items"`
	}
	pvErr := send(ctx, at(rc.Get(), "api/v1", "", "persistentvolumes", ""), &pvs)
	if podErr != nil {
		return nil, nil, podErr
	}
	if pvErr != nil {
		return nil, nil, pvErr
	}
	if !complete {
		return nil, nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("the cluster has more pods than one scan reads — cannot check where `%s`'s pods would fit, so it is not drained", node)}
	}
	return pods, pvs.Items, nil
}

// evictAll evicts through the Eviction API, which honours PodDisruptionBudgets. A 429 is the
// budget saying "not now": the drain's answer, not its failure. Anything else stops the drain.
func evictAll(ctx context.Context, rc rest.Interface, pods []podObj, dry bool) (evicted, blocked []string, err error) {
	evicted, blocked = []string{}, []string{}
	for _, p := range pods {
		body := map[string]any{"metadata": map[string]string{"name": p.Metadata.Name, "namespace": p.Metadata.Namespace}}
		if dry {
			body["deleteOptions"] = map[string]any{"dryRun": []string{"All"}}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return evicted, blocked, err
		}
		r := at(rc.Post(), "api/v1", p.Metadata.Namespace, "pods", p.Metadata.Name).SubResource("eviction").SetHeader("Content-Type", "application/json").Body(raw)
		switch err := send(ctx, r, nil); {
		case err == nil:
			evicted = append(evicted, p.key())
		case apierrors.IsTooManyRequests(err):
			blocked = append(blocked, p.key())
		default:
			return evicted, blocked, err
		}
	}
	return evicted, blocked, nil
}

func drainText(node string, dry bool, r drainResult) string {
	var b strings.Builder
	verb := "evicted"
	if dry {
		b.WriteString("validated — ")
		verb = "would evict"
	} else {
		fmt.Fprintf(&b, "node `%s` cordoned; ", node)
	}
	fmt.Fprintf(&b, "%s %d pod(s)", verb, len(r.Evicted))
	if len(r.Blocked) > 0 {
		fmt.Fprintf(&b, ", %d blocked by a PodDisruptionBudget (%s)", len(r.Blocked), strings.Join(r.Blocked, ", "))
	}
	if len(r.Pinned) > 0 {
		via := make([]string, len(r.Pinned))
		for i, x := range r.Pinned {
			via[i] = x.Pod + " via PVC " + x.Claim
		}
		fmt.Fprintf(&b, ", %d kept on the node because their volume exists only there (%s) — they stay up unless the node itself goes down", len(r.Pinned), strings.Join(via, ", "))
	}
	fmt.Fprintf(&b, ", %d left in place (DaemonSet, static or finished)", len(r.Skipped))
	fmt.Fprintf(&b, "; moved requests %s / %s onto %s / %s free elsewhere", r.Capacity.Moving.Memory, r.Capacity.Moving.CPU, r.Capacity.Free.Memory, r.Capacity.Free.CPU)
	return b.String()
}

// drain cordons a node, then evicts what it can. The reads and every refusal come first, so a
// refused drain has changed nothing; once the cordon is sent, an eviction that fails for any reason
// but a PodDisruptionBudget stops the drain with the node left cordoned (uncordon undoes that).
func (e env) drain() mcpserver.Tool {
	return e.nodeTool("k8s_drain", "drain", func(ctx context.Context, rc rest.Interface, node string, dry bool) (any, error) {
		target, others, err := assertCanTakeOut(ctx, rc, node)
		if err != nil {
			return nil, err
		}
		pods, pvs, err := e.readScan(ctx, rc, node)
		if err != nil {
			return nil, err
		}
		plan, err := planDrain(pods, pvs, node, others)
		if err != nil {
			return nil, err
		}
		if !dry && !target.Spec.Unschedulable {
			if err := patchNode(ctx, rc, node, true); err != nil {
				return nil, err
			}
		}
		out := drainResult{Action: "drain", Node: node, DryRun: dry, Pinned: plan.pinned, Skipped: plan.skipped}
		if out.Evicted, out.Blocked, err = evictAll(ctx, rc, plan.toEvict, dry); err != nil {
			return nil, err
		}
		out.Capacity.Moving = capacityPair{fmtCPU(plan.moving.cpu), fmtMem(plan.moving.mem)}
		out.Capacity.Free = capacityPair{fmtCPU(plan.free.cpu), fmtMem(plan.free.mem)}
		out.Result = drainText(node, dry, out)
		return out, nil
	})
}
