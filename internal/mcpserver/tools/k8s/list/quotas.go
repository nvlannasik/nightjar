package list

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type quotaRow struct {
	Name      string              `json:"name"`
	Namespace string              `json:"namespace"`
	Hard      corev1.ResourceList `json:"hard,omitempty"`
	Used      corev1.ResourceList `json:"used,omitempty"`
}

func quotaTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{k8s.DefNS(c, "k8s_list_resource_quotas", "Failed to list resource quotas", k8s.Path("/api/v1", "resourcequotas"),
		func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().ResourceQuotas(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(q *corev1.ResourceQuota) quotaRow {
				return quotaRow{q.Name, q.Namespace, q.Status.Hard, q.Status.Used}
			}), nil
		})}
}
