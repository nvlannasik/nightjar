package list

import (
	"context"
	"sort"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type configMapRow struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Keys      []string          `json:"keys"`
	Data      map[string]string `json:"data"`
	Age       *mcpserver.JSTime `json:"age,omitempty"`
}

// secretRow carries names and keys only: a Secret's values never reach the model.
type secretRow struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Type      corev1.SecretType `json:"type,omitempty"`
	Keys      []string          `json:"keys"`
	Age       *mcpserver.JSTime `json:"age,omitempty"`
}

// sortedKeys is Object.keys: the API sends map keys sorted.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func configTools(c *k8s.Clients, cfg mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{
		k8s.DefNS(c, "k8s_list_configmaps", "Failed to list configmaps", k8s.Path("/api/v1", "configmaps"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().ConfigMaps(k8s.Namespace(a)).List(ctx, k8s.Limited(cfg))
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(cm *corev1.ConfigMap) configMapRow {
				data := cm.Data
				if data == nil {
					data = map[string]string{}
				}
				return configMapRow{cm.Name, cm.Namespace, sortedKeys(data), data, k8s.Age(cm.CreationTimestamp)}
			}), nil
		}),
		k8s.DefNS(c, "k8s_list_secrets", "Failed to list secrets", k8s.Path("/api/v1", "secrets"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().Secrets(k8s.Namespace(a)).List(ctx, k8s.Limited(cfg))
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(s *corev1.Secret) secretRow {
				return secretRow{s.Name, s.Namespace, s.Type, sortedKeys(s.Data), k8s.Age(s.CreationTimestamp)}
			}), nil
		}),
	}
}
