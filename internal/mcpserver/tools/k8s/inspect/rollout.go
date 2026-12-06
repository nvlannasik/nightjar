package inspect

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Rollout status is the "is this deploy progressing / stuck?" view. Deployment, StatefulSet and
// DaemonSet expose different status fields; they are normalized into one shape (desired / updated
// / ready / available / unavailable + conditions). State only, no metrics.

type condRow struct {
	Type    string `json:"type,omitempty"`
	Status  string `json:"status,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

type rolloutRow struct {
	Kind        string    `json:"kind"`
	Name        string    `json:"name,omitempty"`
	Namespace   string    `json:"namespace,omitempty"`
	Desired     int32     `json:"desired"`
	Updated     int32     `json:"updated"`
	Ready       int32     `json:"ready"`
	Available   int32     `json:"available"`
	Unavailable int32     `json:"unavailable"`
	Complete    bool      `json:"complete"`
	Strategy    string    `json:"strategy,omitempty"`
	Conditions  []condRow `json:"conditions,omitzero"`
}

func newRollout(kind string, m metav1.ObjectMeta, n [5]int32, strategy string, conds []condRow) rolloutRow {
	return rolloutRow{kind, m.Name, m.Namespace, n[0], n[1], n[2], n[3], n[4], n[0] == n[1] && n[0] == n[2] && n[4] == 0, strategy, conds}
}

func rolloutDeployment(w *appsv1.Deployment) rolloutRow {
	s := w.Status
	desired := int32(0)
	if w.Spec.Replicas != nil {
		desired = *w.Spec.Replicas
	}
	return newRollout("deployment", w.ObjectMeta, [5]int32{desired, s.UpdatedReplicas, s.ReadyReplicas, s.AvailableReplicas, s.UnavailableReplicas},
		string(w.Spec.Strategy.Type), k8s.MapItemsOpt(s.Conditions, func(c *appsv1.DeploymentCondition) condRow {
			return condRow{string(c.Type), string(c.Status), c.Reason, c.Message}
		}))
}

func rolloutStatefulSet(w *appsv1.StatefulSet) rolloutRow {
	s := w.Status
	desired := int32(0)
	if w.Spec.Replicas != nil {
		desired = *w.Spec.Replicas
	}
	return newRollout("statefulset", w.ObjectMeta, [5]int32{desired, s.UpdatedReplicas, s.ReadyReplicas, s.AvailableReplicas, 0},
		string(w.Spec.UpdateStrategy.Type), k8s.MapItemsOpt(s.Conditions, func(c *appsv1.StatefulSetCondition) condRow {
			return condRow{string(c.Type), string(c.Status), c.Reason, c.Message}
		}))
}

func rolloutDaemonSet(w *appsv1.DaemonSet) rolloutRow {
	s := w.Status
	return newRollout("daemonset", w.ObjectMeta, [5]int32{s.DesiredNumberScheduled, s.UpdatedNumberScheduled, s.NumberReady, s.NumberAvailable, s.NumberUnavailable},
		string(w.Spec.UpdateStrategy.Type), k8s.MapItemsOpt(s.Conditions, func(c *appsv1.DaemonSetCondition) condRow {
			return condRow{string(c.Type), string(c.Status), c.Reason, c.Message}
		}))
}

func rolloutTool(c *k8s.Clients) mcpserver.Tool {
	kind := func(a mcpserver.Args) string {
		if k := a.Str("kind"); k != "" {
			return k
		}
		return "deployment"
	}
	label := func(a mcpserver.Args) string {
		return fmt.Sprintf("Failed to get rollout status for %s %s/%s", kind(a), k8s.Namespace(a), a.Str("name"))
	}
	return k8s.DefNSL(c, "k8s_get_rollout_status", label,
		func(a mcpserver.Args) string {
			plural := map[string]string{"deployment": "deployments", "statefulset": "statefulsets", "daemonset": "daemonsets"}[kind(a)]
			return k8s.Path("/apis/apps/v1", plural+"/"+a.Str("name"))(a)
		}, func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			name, ns := a.Str("name"), k8s.Namespace(a)
			if name == "" {
				return nil, &mcpserver.ValidationError{Msg: "name: Too small: expected string to have >=1 characters"}
			}
			apps := kc.AppsV1()
			switch kind(a) {
			case "statefulset":
				w, err := apps.StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}
				return rolloutStatefulSet(w), nil
			case "daemonset":
				w, err := apps.DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}
				return rolloutDaemonSet(w), nil
			}
			w, err := apps.Deployments(ns).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return nil, err
			}
			return rolloutDeployment(w), nil
		})
}
