package write

import (
	"context"
	"fmt"

	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// recreating are the controllers that bring a replacement. Job pods are excluded on purpose: a
// completed or failed Job does not recreate one.
var recreating = map[string]bool{"ReplicaSet": true, "StatefulSet": true, "DaemonSet": true}

type ownerRef struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Controller bool   `json:"controller"`
}

// findRecreatingOwner is the controller that will recreate a deleted pod, or nil.
func findRecreatingOwner(owners []ownerRef) *ownerRef {
	for i := range owners {
		if owners[i].Controller && recreating[owners[i].Kind] {
			return &owners[i]
		}
	}
	return nil
}

type deletePodResult struct {
	Action string `json:"action"`
	Pod    string `json:"pod"`
	Owner  string `json:"owner"`
	DryRun bool   `json:"dryRun"`
	Result string `json:"result"`
}

// deletePod has no GitOps guard on purpose: like rollout_restart, a recreated pod is reconcile-safe.
func (e env) deletePod() mcpserver.Tool {
	return mcpserver.Def("k8s_delete_pod", func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "namespace")
		is.str(a, "pod")
		ns, pod, dry := a.Str("namespace"), a.Str("pod"), dryOf(a)
		if err := e.admit(is, ns); err != nil {
			return nil, err
		}
		return e.run(fmt.Sprintf("Failed to delete pod `%s/%s`", ns, pod), func(rc rest.Interface) (any, error) {
			var cur struct {
				Metadata struct {
					OwnerReferences []ownerRef `json:"ownerReferences"`
				} `json:"metadata"`
			}
			if err := send(ctx, at(rc.Get(), "api/v1", ns, "pods", pod), &cur); err != nil {
				return nil, err
			}
			owner := findRecreatingOwner(cur.Metadata.OwnerReferences)
			if owner == nil {
				return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("pod `%s/%s` has no recreating controller (ReplicaSet/StatefulSet/DaemonSet) — "+
					"deleting it would not bring a replacement; that is an outage, not a remediation", ns, pod)}
			}
			del := at(rc.Delete(), "api/v1", ns, "pods", pod)
			if dry {
				del = del.Param("dryRun", "All")
			}
			if err := send(ctx, del, nil); err != nil {
				return nil, err
			}
			who := owner.Kind + "/" + owner.Name
			out := deletePodResult{"delete_pod", ns + "/" + pod, who, dry, fmt.Sprintf("pod deleted — %s is recreating it", who)}
			if dry {
				out.Result = fmt.Sprintf("validated — pod exists and %s will recreate it (nothing was changed)", who)
			}
			return out, nil
		})
	})
}
