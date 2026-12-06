package list

import (
	"bytes"
	"context"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// containerRow: containers (name + image) belong in every workload listing, because "what image
// tag runs where" is unanswerable without them and image-change remediations need the current
// repository in context.
type containerRow struct {
	Name  string `json:"name"`
	Image string `json:"image,omitempty"`
}

func containersOf(tpl corev1.PodTemplateSpec) []containerRow {
	return k8s.MapItems(tpl.Spec.Containers, func(c *corev1.Container) containerRow { return containerRow{c.Name, c.Image} })
}

type deploymentRow struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	Replicas          *int32            `json:"replicas,omitempty"`
	ReadyReplicas     int32             `json:"readyReplicas"`
	AvailableReplicas int32             `json:"availableReplicas"`
	Containers        []containerRow    `json:"containers"`
	Age               *mcpserver.JSTime `json:"age,omitempty"`
}

type statefulSetRow struct {
	Name          string            `json:"name"`
	Namespace     string            `json:"namespace"`
	Replicas      *int32            `json:"replicas,omitempty"`
	ReadyReplicas int32             `json:"readyReplicas"`
	Containers    []containerRow    `json:"containers"`
	Age           *mcpserver.JSTime `json:"age,omitempty"`
}

type daemonSetRow struct {
	Name       string            `json:"name"`
	Namespace  string            `json:"namespace"`
	Desired    int32             `json:"desired"`
	Ready      int32             `json:"ready"`
	Available  int32             `json:"available"`
	Containers []containerRow    `json:"containers"`
	Age        *mcpserver.JSTime `json:"age,omitempty"`
}

// replicaSetRow is rollout history: the active RS (desired > 0) vs stale ones, by owning
// Deployment and revision. `images` is what makes it usable for a rollback: the image a rollback
// should go back to is read here instead of guessed (bench A03, 2026-09-25: an invented
// `nginx:latest`).
type replicaSetRow struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Owner     string            `json:"owner,omitempty"`
	Revision  string            `json:"revision,omitempty"`
	Desired   int32             `json:"desired"`
	Ready     int32             `json:"ready"`
	Age       *mcpserver.JSTime `json:"age,omitempty"`
	Images    imageMap          `json:"images"`
}

// imageMap is Object.fromEntries(containers.map(c => [c.name, c.image])): insertion order, a
// repeated name keeps its first position and its last image, an undefined image is not printed.
type imageMap struct {
	names  []string
	images map[string]string
}

func (m imageMap) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, n := range m.names {
		if m.images[n] == "" {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		k, _ := response.Marshal(n)
		v, _ := response.Marshal(m.images[n])
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func imagesOf(tpl corev1.PodTemplateSpec) imageMap {
	m := imageMap{images: map[string]string{}}
	for _, c := range tpl.Spec.Containers {
		if _, seen := m.images[c.Name]; !seen {
			m.names = append(m.names, c.Name)
		}
		m.images[c.Name] = c.Image
	}
	return m
}

func controllerOf(refs []metav1.OwnerReference) string {
	for _, o := range refs {
		if o.Controller != nil && *o.Controller {
			return o.Name
		}
	}
	return ""
}

func deref(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

func workloadTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{
		k8s.DefNS(c, "k8s_list_deployments", "Failed to list deployments", k8s.Path("/apis/apps/v1", "deployments"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.AppsV1().Deployments(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(d *appsv1.Deployment) deploymentRow {
				return deploymentRow{d.Name, d.Namespace, d.Spec.Replicas, d.Status.ReadyReplicas, d.Status.AvailableReplicas,
					containersOf(d.Spec.Template), k8s.Age(d.CreationTimestamp)}
			}), nil
		}),
		k8s.DefNS(c, "k8s_list_statefulsets", "Failed to list statefulsets", k8s.Path("/apis/apps/v1", "statefulsets"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.AppsV1().StatefulSets(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(s *appsv1.StatefulSet) statefulSetRow {
				return statefulSetRow{s.Name, s.Namespace, s.Spec.Replicas, s.Status.ReadyReplicas, containersOf(s.Spec.Template), k8s.Age(s.CreationTimestamp)}
			}), nil
		}),
		k8s.DefNS(c, "k8s_list_daemonsets", "Failed to list daemonsets", k8s.Path("/apis/apps/v1", "daemonsets"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.AppsV1().DaemonSets(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(d *appsv1.DaemonSet) daemonSetRow {
				return daemonSetRow{d.Name, d.Namespace, d.Status.DesiredNumberScheduled, d.Status.NumberReady, d.Status.NumberAvailable,
					containersOf(d.Spec.Template), k8s.Age(d.CreationTimestamp)}
			}), nil
		}),
		k8s.DefNS(c, "k8s_list_replicasets", "Failed to list ReplicaSets", k8s.Path("/apis/apps/v1", "replicasets"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.AppsV1().ReplicaSets(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(r *appsv1.ReplicaSet) replicaSetRow {
				return replicaSetRow{r.Name, r.Namespace, controllerOf(r.OwnerReferences), r.Annotations["deployment.kubernetes.io/revision"],
					deref(r.Spec.Replicas), r.Status.ReadyReplicas, k8s.Age(r.CreationTimestamp), imagesOf(r.Spec.Template)}
			}), nil
		}),
	}
}
