package list

import (
	"context"
	"fmt"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type serviceRow struct {
	Name       string             `json:"name"`
	Namespace  string             `json:"namespace"`
	Type       corev1.ServiceType `json:"type,omitempty"`
	ClusterIP  string             `json:"clusterIP,omitempty"`
	ExternalIP *string            `json:"externalIP"`
	Ports      []string           `json:"ports,omitempty"`
	Age        *mcpserver.JSTime  `json:"age,omitempty"`
}

// networkPolicyRow serves "traffic is blocked" investigations. An empty podSelector selects ALL
// pods; a policyType of Ingress with no matching rule is deny-all.
type networkPolicyRow struct {
	Name         string                    `json:"name"`
	Namespace    string                    `json:"namespace"`
	PodSelector  any                       `json:"podSelector"`
	PolicyTypes  []networkingv1.PolicyType `json:"policyTypes,omitempty"`
	IngressRules int                       `json:"ingressRules"`
	EgressRules  int                       `json:"egressRules"`
	Age          *mcpserver.JSTime         `json:"age,omitempty"`
}

type ingressRow struct {
	Name         string            `json:"name"`
	Namespace    string            `json:"namespace"`
	IngressClass *string           `json:"ingressClass,omitempty"`
	Rules        []ingressRule     `json:"rules,omitempty"`
	Age          *mcpserver.JSTime `json:"age,omitempty"`
}

type ingressRule struct {
	Host  string   `json:"host,omitempty"`
	Paths []string `json:"paths,omitempty"`
}

// undef spells a value TypeScript would have interpolated as undefined.
func undef(s string) string {
	if s == "" {
		return "undefined"
	}
	return s
}

func shapeService(s *corev1.Service) serviceRow {
	row := serviceRow{Name: s.Name, Namespace: s.Namespace, Type: s.Spec.Type, ClusterIP: s.Spec.ClusterIP, Age: k8s.Age(s.CreationTimestamp)}
	if ing := s.Status.LoadBalancer.Ingress; len(ing) > 0 && ing[0].IP != "" {
		row.ExternalIP = &ing[0].IP
	}
	for _, p := range s.Spec.Ports {
		row.Ports = append(row.Ports, fmt.Sprintf("%d:%s/%s", p.Port, p.TargetPort.String(), undef(string(p.Protocol))))
	}
	return row
}

func shapeNetworkPolicy(np *networkingv1.NetworkPolicy) networkPolicyRow {
	var selector any = "(all pods in namespace)"
	if len(np.Spec.PodSelector.MatchLabels) > 0 {
		selector = np.Spec.PodSelector.MatchLabels
	}
	return networkPolicyRow{np.Name, np.Namespace, selector, np.Spec.PolicyTypes, len(np.Spec.Ingress), len(np.Spec.Egress), k8s.Age(np.CreationTimestamp)}
}

func shapeIngress(i *networkingv1.Ingress) ingressRow {
	row := ingressRow{Name: i.Name, Namespace: i.Namespace, IngressClass: i.Spec.IngressClassName, Age: k8s.Age(i.CreationTimestamp)}
	for _, r := range i.Spec.Rules {
		rule := ingressRule{Host: r.Host}
		if r.HTTP != nil {
			for _, p := range r.HTTP.Paths {
				name, port := "undefined", "undefined"
				if svc := p.Backend.Service; svc != nil {
					name = undef(svc.Name)
					if svc.Port.Number != 0 {
						port = strconv.Itoa(int(svc.Port.Number))
					}
				}
				rule.Paths = append(rule.Paths, undef(p.Path)+" → "+name+":"+port)
			}
		}
		row.Rules = append(row.Rules, rule)
	}
	return row
}

func networkTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{
		k8s.DefNS(c, "k8s_list_services", "Failed to list services", k8s.Path("/api/v1", "services"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().Services(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, shapeService), nil
		}),
		k8s.DefNS(c, "k8s_list_network_policies", "Failed to list NetworkPolicies", k8s.Path("/apis/networking.k8s.io/v1", "networkpolicies"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.NetworkingV1().NetworkPolicies(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, shapeNetworkPolicy), nil
		}),
		k8s.DefNS(c, "k8s_list_ingresses", "Failed to list ingresses", k8s.Path("/apis/networking.k8s.io/v1", "ingresses"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.NetworkingV1().Ingresses(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, shapeIngress), nil
		}),
		endpointsTool(c),
	}
}
