package inspect

import (
	"context"
	"math"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Cluster-wide pod health in ONE call (health.ts). Every other list tool is per-namespace, so
// "is anything broken?" cost one call per namespace and was answered from a partial sample. This
// one trades a wide read for a narrow, complete one: scan everything, return only what is wrong.

// pageLimit is deliberately not K8S_LIST_LIMIT: that cap keeps a namespace listing from being
// truncated into garbage, while here the response is already a summary, so capping the scan would
// bring back the silent-partial-answer bug. Page through everything and say so if the guard trips.
const (
	pageLimit      = 500
	maxPodsScanned = 10000
)

// podPager reads one page of pods after the continue token cont.
type podPager func(ctx context.Context, cont string) (*corev1.PodList, error)

// scanPods follows the continue tokens; complete is false when the ceiling cut the scan short.
func scanPods(ctx context.Context, page podPager) (pods []corev1.Pod, complete bool, err error) {
	cont := ""
	for {
		res, err := page(ctx, cont)
		if err != nil {
			return nil, false, err
		}
		pods = append(pods, res.Items...)
		if cont = res.Continue; cont == "" {
			return pods, true, nil
		}
		if len(pods) >= maxPodsScanned {
			return pods, false, nil
		}
	}
}

func healthTool(c *k8s.Clients, cfg mcpserver.Config, now func() time.Time) mcpserver.Tool {
	return k8s.Def(c, "k8s_cluster_health", "Failed to read cluster health", func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		// No .int(): a model that answers "90.0" or "1.5" would get a raw ZodError back from the
		// tool it reaches for FIRST on every mention. The value only feeds a multiplication.
		window := 60.0
		if v, ok := a["restart_window_minutes"].(float64); ok {
			if v <= 0 {
				return nil, &mcpserver.ValidationError{Msg: "restart_window_minutes: Too small: expected number to be >0"}
			}
			window = v
		}
		pods := kc.CoreV1().Pods(a.Str("namespace")) // "" is all namespaces: blankToUndefined
		timeout := int64(math.Ceil(cfg.UpstreamTimeout.Seconds()))
		list, complete, err := scanPods(ctx, func(ctx context.Context, cont string) (*corev1.PodList, error) {
			return pods.List(ctx, metav1.ListOptions{Limit: pageLimit, Continue: cont, TimeoutSeconds: &timeout})
		})
		if err != nil {
			return nil, err
		}
		return shapeClusterHealth(list, complete, math.Max(1, jsRound(window)), now()), nil
	})
}

// jsRound is Math.round: halves go up.
func jsRound(f float64) float64 { return math.Floor(f + 0.5) }
