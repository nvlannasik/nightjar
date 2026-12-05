package list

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

// nodeRow is one node as the listing reports it. unschedulable, taints and pressure are here, not
// only in k8s_describe_node, because they are what a Pending pod or a node alert turns on and the
// list is the call the model makes first: a pod Pending on `untolerated taint
// {node.kubernetes.io/unschedulable}` is waiting on a cordoned node, not on a missing toleration
// (bench A16, 2026-11-14). `false` is stated rather than omitted so "not cordoned" is a fact the
// model read.
type nodeRow struct {
	Name          string              `json:"name"`
	Status        string              `json:"status,omitempty"`
	Unschedulable bool                `json:"unschedulable"`
	Taints        []string            `json:"taints"`
	Pressure      []string            `json:"pressure"`
	Roles         []string            `json:"roles"`
	Capacity      corev1.ResourceList `json:"capacity,omitempty"`
	Allocatable   corev1.ResourceList `json:"allocatable,omitempty"`
	Age           *mcpserver.JSTime   `json:"age,omitempty"`
}

const rolePrefix = "node-role.kubernetes.io/"

func shapeNode(n *corev1.Node) nodeRow {
	row := nodeRow{Name: n.Name, Unschedulable: n.Spec.Unschedulable, Taints: []string{}, Pressure: []string{}, Roles: []string{},
		Capacity: n.Status.Capacity, Allocatable: n.Status.Allocatable, Age: k8s.Age(n.CreationTimestamp)}
	for _, c := range n.Status.Conditions {
		switch {
		case c.Type == corev1.NodeReady:
			if row.Status == "" {
				row.Status = string(c.Status)
			}
		case c.Status == corev1.ConditionTrue:
			row.Pressure = append(row.Pressure, string(c.Type))
		}
	}
	for _, t := range n.Spec.Taints {
		s := t.Key
		if t.Value != "" {
			s += "=" + t.Value
		}
		row.Taints = append(row.Taints, s+":"+string(t.Effect))
	}
	for l := range n.Labels {
		if strings.HasPrefix(l, rolePrefix) {
			row.Roles = append(row.Roles, strings.Replace(l, rolePrefix, "", 1))
		}
	}
	sort.Strings(row.Roles) // the API sends labels sorted
	return row
}

func nodeTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{k8s.Def(c, "k8s_list_nodes", "Failed to list nodes",
		func(ctx context.Context, kc kubernetes.Interface, _ mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, shapeNode), nil
		})}
}
