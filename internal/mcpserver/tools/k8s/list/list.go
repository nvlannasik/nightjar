// Package list holds the Kubernetes read tools that list or fetch objects: one file per resource
// family, each a port of the matching devops-mcp-server/src/tools/kubernetes/handlers/*.ts.
package list

import (
	"context"
	"math"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

const service = "kubernetes"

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

type kubeFn func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error)

// def is a tool whose failures read "<label>: <cause>", as withUpstream("kubernetes", label, ...)
// did. The client is built lazily in TypeScript, so a server with no usable kubeconfig failed
// here, per call, and kept serving every other tool; c.Ready() does the same.
func def(c *k8s.Clients, name, label string, fn kubeFn) mcpserver.Tool {
	return defL(c, name, func(mcpserver.Args) string { return label }, fn)
}

// defL is def with a label that names the arguments.
func defL(c *k8s.Clients, name string, label func(mcpserver.Args) string, fn kubeFn) mcpserver.Tool {
	return mcpserver.Def(name, func(ctx context.Context, a mcpserver.Args) (any, error) {
		err := c.Ready()
		if err == nil {
			var out any
			if out, err = fn(ctx, c.Kube, a); err == nil {
				return out, nil
			}
		}
		return nil, mcpserver.WithUpstream(service, label(a), err)
	})
}

// mapItems is `items.map(f)`: an empty list is `[]`, never null.
func mapItems[T, R any](in []T, f func(*T) R) []R {
	out := make([]R, 0, len(in))
	for i := range in {
		out = append(out, f(&in[i]))
	}
	return out
}

// age is a creationTimestamp as client-node hands it back: a Date, absent when the API sent none.
func age(t metav1.Time) *mcpserver.JSTime { return ageP(&t) }

func ageP(t *metav1.Time) *mcpserver.JSTime {
	if t == nil || t.IsZero() {
		return nil
	}
	return &mcpserver.JSTime{Time: t.Time}
}

// limited is the options of a list that K8S_LIST_LIMIT caps (configmaps, secrets): the API
// returns at most `limit` items and the rest are not fetched, with no note in the answer.
func limited(cfg mcpserver.Config) metav1.ListOptions {
	timeout := int64(math.Ceil(cfg.UpstreamTimeout.Seconds()))
	return metav1.ListOptions{Limit: int64(cfg.K8sListLimit), TimeoutSeconds: &timeout}
}
