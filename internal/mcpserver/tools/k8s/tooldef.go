package k8s

import (
	"context"
	"math"
	"path"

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
	return DefNSL(c, name, label, nil, fn)
}

// NSPath is the REST path a namespaced tool reads, with the namespace segment still in it.
type NSPath func(a mcpserver.Args) string

// Path is the path of a namespaced collection: Path("/apis/apps/v1", "deployments") is
// /apis/apps/v1/namespaces/<ns>/deployments, and tail may carry "/name" or "/name/log".
func Path(gv, tail string) NSPath {
	return func(a mcpserver.Args) string { return gv + "/namespaces/" + a.Str("namespace") + "/" + tail }
}

// DefNS is Def for a tool that reads one namespace; see DefNSL.
func DefNS(c *Clients, name, label string, p NSPath, fn KubeFn) mcpserver.Tool {
	return DefNSL(c, name, func(mcpserver.Args) string { return label }, p, fn)
}

// DefNSL is DefL for a tool that reads one namespace. A model sometimes sends namespace "": zod's
// default() only fills an absent key, so TypeScript built `/namespaces//pods`, which the apiserver
// cleans to `/namespaces/pods` and answers with its own error (`namespaces "pods" not found`, or
// "the server could not find the requested resource" for a group). client-go would silently list
// the whole cluster instead, a false answer, so the same request is sent and its error returned.
func DefNSL(c *Clients, name string, label func(mcpserver.Args) string, p NSPath, fn KubeFn) mcpserver.Tool {
	return mcpserver.Def(name, func(ctx context.Context, a mcpserver.Args) (any, error) {
		err := c.Ready()
		if err == nil {
			if ns, present := a["namespace"]; p != nil && present && ns == "" {
				err = c.Kube.CoreV1().RESTClient().Get().AbsPath(path.Clean(p(a))).Do(ctx).Error() // Error, not Raw: only it reads the API's own message
			}
		}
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
