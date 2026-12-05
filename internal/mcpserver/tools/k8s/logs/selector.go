// Package logs holds k8s_get_pod_logs.
package logs

import (
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
)

type pick struct {
	container, because string
	otherContainers    []string
	initContainers     []string
}

// pickContainer is which container's logs to read when the caller did not say, for a pod with more
// than one. Kubernetes refuses the call outright ("a container name must be specified for pod
// loki-0, choose one of: [loki loki-sc-rules]") and the model spends a tool round learning the
// names; a Slack mention has two rounds in total. 11 of 59 pods in the cluster had more than one
// container, so this is the ordinary case.
//
// The pick is the container most likely to be the one asked about: the one that restarted (for
// `previous: true`, the crash is in a restarted container by definition), else one that is not
// ready (with sidecars the main container is often healthy while the proxy beside it fails
// readiness), else the pod's own `kubectl.kubernetes.io/default-container` annotation, which
// kubectl honours and the API does not, else the first. The answer always names what was read,
// why, and what else exists, so a wrong guess costs a sentence to notice.
func pickContainer(pod *corev1.Pod, previous bool) *pick {
	var names []string
	for _, c := range pod.Spec.Containers {
		names = append(names, c.Name)
	}
	if len(names) < 2 {
		return nil
	}
	status := map[string]corev1.ContainerStatus{}
	for _, s := range pod.Status.ContainerStatuses {
		status[s.Name] = s
	}
	restarts := func(n string) int32 { return status[n].RestartCount }
	byRestarts := slices.Clone(names)
	slices.SortStableFunc(byRestarts, func(a, b string) int { return int(restarts(b) - restarts(a)) })
	restarted := slices.IndexFunc(byRestarts, func(n string) bool { return restarts(n) > 0 })
	notReady := slices.IndexFunc(byRestarts, func(n string) bool { s, ok := status[n]; return ok && !s.Ready })
	annotated := pod.Annotations["kubectl.kubernetes.io/default-container"]

	var p pick
	switch {
	case previous && restarted >= 0:
		p.container = byRestarts[restarted]
		p.because = fmt.Sprintf("it restarted %d time(s) — the previous instance is the crashed one", restarts(p.container))
	case notReady >= 0:
		p.container = byRestarts[notReady]
		p.because = "it is not ready"
		if r := restarts(p.container); r > 0 {
			p.because += fmt.Sprintf(" (%d restart(s))", r)
		}
	case restarted >= 0:
		p.container = byRestarts[restarted]
		p.because = fmt.Sprintf("it restarted %d time(s)", restarts(p.container))
	case annotated != "" && slices.Contains(names, annotated):
		p.container, p.because = annotated, "the pod's kubectl.kubernetes.io/default-container annotation names it — nothing is failing"
	default:
		p.container, p.because = names[0], "it is the first container — nothing is failing"
	}
	p.otherContainers = slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == p.container })
	for _, c := range pod.Spec.InitContainers {
		p.initContainers = append(p.initContainers, c.Name)
	}
	return &p
}
