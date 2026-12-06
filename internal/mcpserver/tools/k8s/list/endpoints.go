package list

import (
	"cmp"
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type endpointsRow struct {
	Service       string     `json:"service,omitempty"`
	Namespace     string     `json:"namespace,omitempty"`
	ReadyCount    int        `json:"readyCount"` // 0 -> the Service has no backends -> 503 / connection refused
	NotReadyCount int        `json:"notReadyCount"`
	Ready         []endpoint `json:"ready"`
	NotReady      []endpoint `json:"notReady"`
	Ports         []string   `json:"ports"`
}

type endpoint struct {
	IP     string `json:"ip"`
	Target string `json:"target,omitempty"`
	Node   string `json:"node,omitempty"`
}

func addrOf(a corev1.EndpointAddress) endpoint {
	e := endpoint{IP: a.IP}
	if a.TargetRef != nil {
		e.Target = a.TargetRef.Name
	}
	if a.NodeName != nil {
		e.Node = *a.NodeName
	}
	return e
}

func shapeEndpoints(ep *corev1.Endpoints) endpointsRow {
	row := endpointsRow{Service: ep.Name, Namespace: ep.Namespace, Ready: []endpoint{}, NotReady: []endpoint{}, Ports: []string{}}
	seen := map[string]bool{}
	for _, s := range ep.Subsets {
		for _, a := range s.Addresses {
			row.Ready = append(row.Ready, addrOf(a))
		}
		for _, a := range s.NotReadyAddresses {
			e := addrOf(a)
			e.Node = "" // a not-ready address is listed with its pod only
			row.NotReady = append(row.NotReady, e)
		}
		for _, p := range s.Ports {
			proto := cmp.Or(string(p.Protocol), "TCP")
			if key := fmt.Sprintf("%s:%d/%s", p.Name, p.Port, proto); !seen[key] {
				seen[key] = true
				row.Ports = append(row.Ports, key)
			}
		}
	}
	row.ReadyCount, row.NotReadyCount = len(row.Ready), len(row.NotReady)
	return row
}

func endpointsTool(c *k8s.Clients) mcpserver.Tool {
	label := func(a mcpserver.Args) string {
		return fmt.Sprintf("Failed to get endpoints for service %s/%s", k8s.Namespace(a), a.Str("service"))
	}
	return k8s.DefNSL(c, "k8s_get_endpoints", label,
		func(a mcpserver.Args) string { return k8s.Path("/api/v1", "endpoints/"+a.Str("service"))(a) }, func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			if a.Str("service") == "" {
				return nil, &mcpserver.ValidationError{Msg: "service: Too small: expected string to have >=1 characters"}
			}
			ep, err := kc.CoreV1().Endpoints(k8s.Namespace(a)).Get(ctx, a.Str("service"), metav1.GetOptions{})
			if err != nil {
				return nil, err
			}
			return shapeEndpoints(ep), nil
		})
}
