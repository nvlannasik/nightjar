// Package describe holds the "describe"-style readers: the depth the list tools omit. They report
// Kubernetes API state and config only (container states, termination reasons, conditions, taints,
// requests/limits, capacity), never live CPU/memory usage, which is Prometheus' job.
package describe

import (
	"context"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Tools returns the describe tools.
func Tools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{podTool(c), nodeTool(c)}
}

// jsDateString is a Date in a template literal (Date.prototype.toString) in the process's zone;
// a zero date is what the wire's null deserialized to, and prints as "null".
func jsDateString(t metav1.Time) string {
	if t.IsZero() {
		return "null"
	}
	l := t.In(time.Local)
	zone := "Coordinated Universal Time" // shortcut: other zones print their abbreviation, not ICU's long name
	if name, off := l.Zone(); off != 0 {
		zone = name
	}
	return l.Format("Mon Jan 02 2006 15:04:05 GMT-0700") + " (" + zone + ")"
}

// describeState is the one-line human summary of a container state; the crash/OOM signal lives
// here. "" is undefined.
func describeState(s corev1.ContainerState) string {
	switch {
	case s.Running != nil:
		return "Running (since " + jsDateString(s.Running.StartedAt) + ")"
	case s.Waiting != nil:
		w := s.Waiting
		return "Waiting: " + orQuestion(w.Reason) + dash(w.Message)
	case s.Terminated != nil:
		t := s.Terminated
		return fmt.Sprintf("Terminated: %s (exit %d)%s", orQuestion(t.Reason), t.ExitCode, dash(t.Message))
	}
	return ""
}

func orQuestion(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

func dash(msg string) string {
	if msg == "" {
		return ""
	}
	return " — " + msg
}

type condRow struct {
	Type    string `json:"type,omitempty"`
	Status  string `json:"status,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

type containerRow struct {
	Name      string `json:"name,omitempty"`
	Ready     bool   `json:"ready"`
	Restarts  int32  `json:"restarts"`
	Image     string `json:"image,omitempty"`
	State     string `json:"state,omitempty"`
	LastState string `json:"lastState,omitempty"` // the previous termination: why it restarted
}

type resourcesRow struct {
	Name     string              `json:"name,omitempty"`
	Requests corev1.ResourceList `json:"requests,omitzero"`
	Limits   corev1.ResourceList `json:"limits,omitzero"`
}

// deletion is only present on a pod actually being deleted. A pod stuck Terminating is one of the
// few faults whose cause is a metadata field and nothing else: `finalizers` names the controller
// that has not released it, and deletionTimestamp + terminationGracePeriodSeconds says whether the
// grace period has even elapsed. Absent keys keep the common response small.
type deletion struct {
	DeletionTimestamp             mcpserver.JSTime `json:"deletionTimestamp"`
	TerminationGracePeriodSeconds *int64           `json:"terminationGracePeriodSeconds,omitempty"`
	Finalizers                    []string         `json:"finalizers"`
}

type podDetail struct {
	Name      string            `json:"name,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Phase     string            `json:"phase,omitempty"`
	Reason    string            `json:"reason,omitempty"` // pod-level, e.g. Evicted / NodeAffinity
	Message   string            `json:"message,omitempty"`
	Node      string            `json:"node,omitempty"`
	PodIP     string            `json:"podIP,omitempty"`
	QOSClass  string            `json:"qosClass,omitempty"`
	StartTime *mcpserver.JSTime `json:"startTime,omitempty"`
	*deletion
	Conditions     []condRow      `json:"conditions,omitzero"`
	InitContainers []containerRow `json:"initContainers,omitzero"`
	Containers     []containerRow `json:"containers"`
	Resources      []resourcesRow `json:"resources,omitzero"` // configured requests/limits, NOT usage
	RecentEvents   []eventBrief   `json:"recentEvents"`
}

func shapeContainer(c *corev1.ContainerStatus) containerRow {
	return containerRow{c.Name, c.Ready, c.RestartCount, c.Image, describeState(c.State), describeState(c.LastTerminationState)}
}

func shapePod(pod *corev1.Pod) podDetail {
	d := podDetail{
		Name: pod.Name, Namespace: pod.Namespace, Phase: string(pod.Status.Phase), Reason: pod.Status.Reason,
		Message: pod.Status.Message, Node: pod.Spec.NodeName, PodIP: pod.Status.PodIP, QOSClass: string(pod.Status.QOSClass),
		StartTime: k8s.AgeP(pod.Status.StartTime),
		Conditions: k8s.MapItemsOpt(pod.Status.Conditions, func(c *corev1.PodCondition) condRow {
			return condRow{string(c.Type), string(c.Status), c.Reason, c.Message}
		}),
		InitContainers: k8s.MapItemsOpt(pod.Status.InitContainerStatuses, shapeContainer),
		Containers:     k8s.MapItems(pod.Status.ContainerStatuses, shapeContainer),
		Resources: k8s.MapItemsOpt(pod.Spec.Containers, func(c *corev1.Container) resourcesRow {
			return resourcesRow{c.Name, c.Resources.Requests, c.Resources.Limits}
		}),
		RecentEvents: []eventBrief{},
	}
	if ts := pod.DeletionTimestamp; ts != nil {
		d.deletion = &deletion{mcpserver.JSTime{Time: ts.Time}, pod.Spec.TerminationGracePeriodSeconds, append([]string{}, pod.Finalizers...)}
	}
	return d
}

type eventBrief struct {
	Type     string           `json:"type,omitempty"`
	Reason   string           `json:"reason,omitempty"`
	Message  string           `json:"message,omitempty"`
	Count    int32            `json:"count,omitempty"`
	LastTime mcpserver.JSTime `json:"lastTime"` // null when the event has none (events.k8s.io events)
}

func millis(t metav1.Time) int64 {
	if t.IsZero() {
		return 0 // new Date(undefined ?? 0)
	}
	return t.UnixMilli()
}

// shapeEvents is like `kubectl describe`: the object's own recent events, newest first. Warnings
// (FailedScheduling, BackOff, Unhealthy, FailedMount) are usually the smoking gun.
func shapeEvents(items []corev1.Event, limit int) []eventBrief {
	sorted := append([]corev1.Event(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool { return millis(sorted[i].LastTimestamp) > millis(sorted[j].LastTimestamp) })
	if len(sorted) > limit {
		sorted = sorted[:limit]
	}
	return k8s.MapItems(sorted, func(e *corev1.Event) eventBrief {
		return eventBrief{e.Type, e.Reason, e.Message, e.Count, mcpserver.JSTime{Time: e.LastTimestamp.Time}}
	})
}

func podTool(c *k8s.Clients) mcpserver.Tool {
	label := func(a mcpserver.Args) string {
		return fmt.Sprintf("Failed to describe pod %s/%s", k8s.Namespace(a), a.Str("pod_name"))
	}
	return k8s.DefNSL(c, "k8s_describe_pod", label,
		func(a mcpserver.Args) string { return k8s.Path("/api/v1", "pods/"+a.Str("pod_name"))(a) }, func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			name, ns := a.Str("pod_name"), k8s.Namespace(a)
			if name == "" {
				return nil, &mcpserver.ValidationError{Msg: "pod_name: Too small: expected string to have >=1 characters"}
			}
			pod, err := kc.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return nil, err
			}
			d := shapePod(pod)
			// the pod's own events: best-effort, so a missing events RBAC never fails the describe
			events, err := kc.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.name=" + name + ",involvedObject.kind=Pod"})
			if err == nil {
				d.RecentEvents = shapeEvents(events.Items, 10)
			}
			return d, nil
		})
}
