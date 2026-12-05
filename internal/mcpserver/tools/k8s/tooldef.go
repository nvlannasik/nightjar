package k8s

import (
	"context"
	"math"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Service is the label every Kubernetes failure carries.
const Service = "kubernetes"

// KubeFn is the body of a Kubernetes read tool.
type KubeFn func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error)

// Def is a tool whose failures read "<label>: <cause>", as withUpstream("kubernetes", label, ...)
// did. The client is built lazily in TypeScript, so a server with no usable kubeconfig failed
// here, per call, and kept serving every other tool; c.Ready() does the same.
func Def(c *Clients, name, label string, fn KubeFn) mcpserver.Tool {
	return DefL(c, name, func(mcpserver.Args) string { return label }, fn)
}

// DefL is Def with a label that names the arguments.
func DefL(c *Clients, name string, label func(mcpserver.Args) string, fn KubeFn) mcpserver.Tool {
	return mcpserver.Def(name, func(ctx context.Context, a mcpserver.Args) (any, error) {
		err := c.Ready()
		if err == nil {
			var out any
			if out, err = fn(ctx, c.Kube, a); err == nil {
				return out, nil
			}
		}
		return nil, mcpserver.WithUpstream(Service, label(a), err)
	})
}

// MapItems is `items.map(f)`: an empty list is `[]`, never null.
func MapItems[T, R any](in []T, f func(*T) R) []R {
	out := make([]R, 0, len(in))
	for i := range in {
		out = append(out, f(&in[i]))
	}
	return out
}

// Age is a creationTimestamp as client-node hands it back: a Date, absent when the API sent none.
func Age(t metav1.Time) *mcpserver.JSTime { return AgeP(&t) }

// AgeP is Age for a pointer (nil is absent).
func AgeP(t *metav1.Time) *mcpserver.JSTime {
	if t == nil || t.IsZero() {
		return nil
	}
	return &mcpserver.JSTime{Time: t.Time}
}

// Limited is the options of a list that K8S_LIST_LIMIT caps: the API returns at most `limit`
// items and the rest are not fetched, with no note in the answer.
func Limited(cfg mcpserver.Config) metav1.ListOptions {
	timeout := int64(math.Ceil(cfg.UpstreamTimeout.Seconds()))
	return metav1.ListOptions{Limit: int64(cfg.K8sListLimit), TimeoutSeconds: &timeout}
}

// MapItemsOpt is `items?.map(f)`: an absent list stays absent (nil), an empty one is `[]`.
func MapItemsOpt[T, R any](in []T, f func(*T) R) []R {
	if in == nil {
		return nil
	}
	return MapItems(in, f)
}
