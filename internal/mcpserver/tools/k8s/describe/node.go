package describe

import (
	"context"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type nodeDetail struct {
	Name string `json:"name,omitempty"`
	// Ready + the pressure conditions (MemoryPressure/DiskPressure/PIDPressure): scheduling signals
	Conditions     []condRow           `json:"conditions,omitzero"`
	Unschedulable  bool                `json:"unschedulable"`
	Taints         []string            `json:"taints,omitzero"`
	Capacity       corev1.ResourceList `json:"capacity,omitzero"`    // total resources (config, not usage)
	Allocatable    corev1.ResourceList `json:"allocatable,omitzero"` // schedulable total (config, not usage)
	KubeletVersion string              `json:"kubeletVersion,omitempty"`
	OS             string              `json:"os,omitempty"`
	Kernel         string              `json:"kernel,omitempty"`
	Roles          []string            `json:"roles"`
}

const rolePrefix = "node-role.kubernetes.io/"

func shapeNode(n *corev1.Node) nodeDetail {
	d := nodeDetail{
		Name: n.Name, Unschedulable: n.Spec.Unschedulable, Capacity: n.Status.Capacity, Allocatable: n.Status.Allocatable,
		KubeletVersion: n.Status.NodeInfo.KubeletVersion, OS: n.Status.NodeInfo.OSImage, Kernel: n.Status.NodeInfo.KernelVersion,
		Conditions: k8s.MapItemsOpt(n.Status.Conditions, func(c *corev1.NodeCondition) condRow {
			return condRow{string(c.Type), string(c.Status), c.Reason, c.Message}
		}),
		Taints: k8s.MapItemsOpt(n.Spec.Taints, func(t *corev1.Taint) string { return t.Key + "=" + t.Value + ":" + string(t.Effect) }),
		Roles:  []string{},
	}
	for l := range n.Labels {
		if strings.HasPrefix(l, rolePrefix) {
			d.Roles = append(d.Roles, strings.Replace(l, rolePrefix, "", 1))
		}
	}
	sort.Strings(d.Roles) // the API sends labels sorted
	return d
}

func nodeTool(c *k8s.Clients) mcpserver.Tool {
	label := func(a mcpserver.Args) string { return "Failed to describe node " + a.Str("name") }
	return k8s.DefL(c, "k8s_describe_node", label, func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		if a.Str("name") == "" {
			return nil, &mcpserver.ValidationError{Msg: "name: Too small: expected string to have >=1 characters"}
		}
		n, err := kc.CoreV1().Nodes().Get(ctx, a.Str("name"), metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return shapeNode(n), nil
	})
}
