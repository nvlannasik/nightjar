package list

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type namespaceRow struct {
	Name   string                `json:"name"`
	Status corev1.NamespacePhase `json:"status,omitempty"`
	Age    *mcpserver.JSTime     `json:"age,omitempty"`
}

func namespaceTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{k8s.Def(c, "k8s_list_namespaces", "Failed to list namespaces",
		func(ctx context.Context, kc kubernetes.Interface, _ mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(n *corev1.Namespace) namespaceRow {
				return namespaceRow{n.Name, n.Status.Phase, k8s.Age(n.CreationTimestamp)}
			}), nil
		})}
}
