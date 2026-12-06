package list

import (
	"context"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type hpaRow struct {
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace"`
	Target          string            `json:"target"`
	MinReplicas     *int32            `json:"minReplicas,omitempty"`
	MaxReplicas     int32             `json:"maxReplicas"`
	CurrentReplicas int32             `json:"currentReplicas,omitempty"`
	DesiredReplicas int32             `json:"desiredReplicas"`
	Age             *mcpserver.JSTime `json:"age,omitempty"`
}

func autoscalingTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{k8s.DefNS(c, "k8s_list_hpas", "Failed to list HPAs", k8s.Path("/apis/autoscaling/v2", "horizontalpodautoscalers"),
		func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.AutoscalingV2().HorizontalPodAutoscalers(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(h *autoscalingv2.HorizontalPodAutoscaler) hpaRow {
				ref := h.Spec.ScaleTargetRef
				return hpaRow{h.Name, h.Namespace, ref.Kind + "/" + ref.Name, h.Spec.MinReplicas, h.Spec.MaxReplicas,
					h.Status.CurrentReplicas, h.Status.DesiredReplicas, k8s.Age(h.CreationTimestamp)}
			}), nil
		})}
}
