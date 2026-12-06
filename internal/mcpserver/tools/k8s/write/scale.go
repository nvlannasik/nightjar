package write

import (
	"context"
	"fmt"
	"strconv"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

type scaleResult struct {
	Action           string  `json:"action"`
	Workload         string  `json:"workload"`
	PreviousReplicas float64 `json:"previousReplicas"`
	NewReplicas      float64 `json:"newReplicas"`
	DryRun           bool    `json:"dryRun"`
	Result           string  `json:"result"`
}

// jsNum is how a template literal prints a number.
func jsNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

type scaleCall struct {
	kind, ns, name, label string
	replicas              float64
	quarantine, dry       bool
}

// scale changes a replica count: bounded by MAX_SCALE_DELTA, and to zero only as an explicit
// quarantine (Guard.ScaleAllowed). The bound applies to the PR path too, so it runs before the
// GitOps preview. DaemonSets have no replicas and are excluded by the schema.
func (e env) scale() mcpserver.Tool {
	return mcpserver.Def("k8s_scale", func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "namespace")
		is.str(a, "name")
		is.integer(a, "replicas", 0) // 0 passes so the guardrail can give the real message
		c := scaleCall{kind: a.Str("kind"), ns: a.Str("namespace"), name: a.Str("name"), dry: dryOf(a)}
		c.quarantine, _ = a.Bool("quarantine") // opt-in, never inferred from replicas == 0
		c.replicas, _ = a["replicas"].(float64)
		if err := e.admit(is, c.ns); err != nil {
			return nil, err
		}
		c.label = workloadLabel(c.kind, c.ns, c.name)
		return e.run("Failed to scale "+c.label, func(rc rest.Interface) (any, error) { return e.scaleOn(ctx, rc, c) })
	})
}

func (e env) scaleOn(ctx context.Context, rc rest.Interface, c scaleCall) (any, error) {
	current, err := readWorkload(ctx, rc, c.kind, c.ns, c.name)
	if err != nil {
		return nil, err
	}
	var from float64
	if current.Spec.Replicas != nil {
		from = *current.Spec.Replicas
	}
	if err := e.guard.ScaleAllowed(from, c.replicas, c.quarantine); err != nil {
		return nil, err
	}
	id := workloadID(c.kind, c.ns, c.name)
	if p, err := previewOrRefuse(current.Metadata.Labels, c.label, c.dry, preview{Workload: id, Action: "scale",
		Changes: []gitOpsChange{{"replicas", from, c.replicas}}}); p != nil || err != nil {
		return refusedOr(p, err)
	}
	body := map[string]any{"spec": map[string]any{"replicas": c.replicas}}
	if err := sendPatch(ctx, workloadReq(rc.Patch(types.StrategicMergePatchType), c.kind, c.ns, c.name), body, c.dry, nil); err != nil {
		return nil, err
	}
	out := scaleResult{"scale", id, from, c.replicas, c.dry, fmt.Sprintf("scaled %s → %s", jsNum(from), jsNum(c.replicas))}
	if c.dry {
		out.Result = "validated (nothing was changed)"
	}
	return out, nil
}
