package list

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type serviceAccountRow struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Secrets   []string          `json:"secrets"`
	Age       *mcpserver.JSTime `json:"age,omitempty"`
}

func serviceAccountTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{k8s.DefNS(c, "k8s_list_service_accounts", "Failed to list service accounts", k8s.Path("/api/v1", "serviceaccounts"),
		func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().ServiceAccounts(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(sa *corev1.ServiceAccount) serviceAccountRow {
				return serviceAccountRow{sa.Name, sa.Namespace, k8s.MapItems(sa.Secrets, func(s *corev1.ObjectReference) string { return s.Name }), k8s.Age(sa.CreationTimestamp)}
			}), nil
		})}
}
