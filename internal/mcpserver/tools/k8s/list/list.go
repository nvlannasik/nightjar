// Package list holds the Kubernetes read tools that list or fetch objects: one file per resource
// family, each a port of the matching devops-mcp-server/src/tools/kubernetes/handlers/*.ts.
package list

import (
	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Tools returns the Kubernetes read tools of this package.
func Tools(c *k8s.Clients, cfg mcpserver.Config) []mcpserver.Tool {
	var out []mcpserver.Tool
	for _, f := range []func(*k8s.Clients, mcpserver.Config) []mcpserver.Tool{
		namespaceTools, nodeTools, workloadTools, storageTools, networkTools, policyTools,
		batchTools, quotaTools, serviceAccountTools, configTools, autoscalingTools, resourceTools,
	} {
		out = append(out, f(c, cfg)...)
	}
	return out
}
