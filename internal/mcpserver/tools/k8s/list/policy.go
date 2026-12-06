package list

import (
	"context"

	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// pdbRow: disruptionsAllowed=0 means no voluntary disruption is permitted right now (it blocks
// node drain and rolling operations).
type pdbRow struct {
	Name               string              `json:"name"`
	Namespace          string              `json:"namespace"`
	MinAvailable       *intstr.IntOrString `json:"minAvailable,omitempty"`
	MaxUnavailable     *intstr.IntOrString `json:"maxUnavailable,omitempty"`
	CurrentHealthy     int32               `json:"currentHealthy"`
	DesiredHealthy     int32               `json:"desiredHealthy"`
	DisruptionsAllowed int32               `json:"disruptionsAllowed"`
	Age                *mcpserver.JSTime   `json:"age,omitempty"`
}

func policyTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{k8s.DefNS(c, "k8s_list_pdbs", "Failed to list PodDisruptionBudgets", k8s.Path("/apis/policy/v1", "poddisruptionbudgets"),
		func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.PolicyV1().PodDisruptionBudgets(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(p *policyv1.PodDisruptionBudget) pdbRow {
				return pdbRow{p.Name, p.Namespace, p.Spec.MinAvailable, p.Spec.MaxUnavailable, p.Status.CurrentHealthy,
					p.Status.DesiredHealthy, p.Status.DisruptionsAllowed, k8s.Age(p.CreationTimestamp)}
			}), nil
		})}
}
