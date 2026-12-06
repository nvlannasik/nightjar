package inspect

import (
	"slices"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// The response must stay small (the agent truncates tool results at 8000 chars, and a truncated
// health report is a lying one). Counts are never capped, only the lists.
const (
	unhealthyCap = 50
	restartedCap = 20
)

// transient waiting reasons only mean "not there yet": still shown when nothing better exists,
// but a real reason on any other container wins.
var transient = []string{"ContainerCreating", "PodInitializing"}

type healthRow struct {
	Namespace   string           `json:"namespace,omitempty"`
	Name        string           `json:"name,omitempty"`
	Status      string           `json:"status,omitempty"`
	Ready       bool             `json:"ready"`
	Restarts    int64            `json:"restarts"`
	Reason      string           `json:"reason,omitempty"`
	Node        string           `json:"node,omitempty"`
	Age         mcpserver.JSTime `json:"age"`
	Terminating bool             `json:"terminating,omitempty"`
	LastRestart string           `json:"lastRestart,omitempty"`
}

type healthScanned struct {
	Pods       int  `json:"pods"`
	Namespaces int  `json:"namespaces"`
	Complete   bool `json:"complete"`
}

type healthSummary struct {
	Running   int `json:"running"`
	Pending   int `json:"pending"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Unknown   int `json:"unknown"`
	NotReady  int `json:"notReady"`
}

type clusterHealth struct {
	Scanned        healthScanned `json:"scanned"`
	Summary        healthSummary `json:"summary"`
	UnhealthyTotal int           `json:"unhealthyTotal"`
	Unhealthy      []healthRow   `json:"unhealthy"`
	RestartedTotal int           `json:"recentlyRestartedTotal"`
	Restarted      []healthRow   `json:"recentlyRestarted"`
	WindowMinutes  float64       `json:"restartWindowMinutes"`
}

// podReason is the single most useful field: CrashLoopBackOff / ImagePullBackOff /
// CreateContainerConfigError come from the waiting state, OOMKilled from the last termination.
func podReason(p *corev1.Pod) string {
	cs := append(slices.Clone(p.Status.InitContainerStatuses), p.Status.ContainerStatuses...)
	var waiting []string
	for _, c := range cs {
		if w := c.State.Waiting; w != nil && w.Reason != "" {
			waiting = append(waiting, w.Reason)
		}
	}
	for _, r := range waiting {
		if !slices.Contains(transient, r) {
			return r
		}
	}
	for _, c := range cs {
		t := ""
		if c.State.Terminated != nil {
			t = c.State.Terminated.Reason
		}
		if t == "" && c.LastTerminationState.Terminated != nil {
			t = c.LastTerminationState.Terminated.Reason
		}
		if t != "" && t != "Completed" {
			return t
		}
	}
	if len(waiting) > 0 {
		return waiting[0]
	}
	return ""
}

// lastRestartAt is the most recent restart across all containers (ms): what separates "crashed
// once last week" from "flapping right now" on a pod that currently reads ready.
func lastRestartAt(p *corev1.Pod) (int64, bool) {
	var last int64
	found := false
	for _, c := range p.Status.ContainerStatuses {
		if t := c.LastTerminationState.Terminated; t != nil && !t.FinishedAt.IsZero() {
			if ms := t.FinishedAt.UnixMilli(); !found || ms > last {
				last, found = ms, true
			}
		}
	}
	return last, found
}

// podReady: a CrashLoopBackOff pod's phase is "Running" with ready:false, so phase alone never
// finds it. Missing statuses read as not-ready: a pod that is not reporting belongs in the report.
func podReady(p *corev1.Pod) bool {
	cs := p.Status.ContainerStatuses
	return len(cs) > 0 && !slices.ContainsFunc(cs, func(c corev1.ContainerStatus) bool { return !c.Ready })
}

// severity: Failed first, then crashlooping, then stuck scheduling. Terminating pods sink: during
// a rolling update the old replicas are legitimately not-ready and would crowd out the real fault.
func severity(phase string, terminating bool) int {
	switch {
	case terminating:
		return 0
	case phase == "Failed":
		return 3
	case phase == "Running" || phase == "Unknown":
		return 2
	}
	return 1
}

func countPhase(s *healthSummary, phase corev1.PodPhase) {
	switch phase {
	case corev1.PodRunning:
		s.Running++
	case corev1.PodPending:
		s.Pending++
	case corev1.PodSucceeded:
		s.Succeeded++
	case corev1.PodFailed:
		s.Failed++
	default:
		s.Unknown++
	}
}

func shapeClusterHealth(pods []corev1.Pod, complete bool, windowMinutes float64, now time.Time) clusterHealth {
	windowMs := windowMinutes * 60 * 1000
	namespaces := map[string]bool{}
	var summary healthSummary
	unhealthy, restarted := []healthRow{}, []healthRow{}
	for i := range pods {
		p := &pods[i]
		if p.Namespace != "" {
			namespaces[p.Namespace] = true
		}
		phase := p.Status.Phase
		countPhase(&summary, phase)
		if phase == corev1.PodSucceeded { // a completed Job pod is not a fault
			continue
		}
		ready := podReady(p)
		if !ready {
			summary.NotReady++
		}
		row := healthRow{p.Namespace, p.Name, string(phase), ready, restartsOf(p), podReason(p), p.Spec.NodeName, mcpserver.JSTime{Time: p.CreationTimestamp.Time}, false, ""}
		if phase == corev1.PodFailed || phase == corev1.PodPending || phase == "Unknown" || !ready {
			row.Terminating = p.DeletionTimestamp != nil
			unhealthy = append(unhealthy, row)
			continue
		}
		// Ready now, but it went down recently: the "it already recovered" case an on-call still wants.
		if last, ok := lastRestartAt(p); ok && float64(now.UnixMilli()-last) <= windowMs {
			row.LastRestart = mcpserver.ISOFromMillis(float64(last))
			restarted = append(restarted, row)
		}
	}
	sort.SliceStable(unhealthy, func(i, j int) bool {
		return severity(unhealthy[i].Status, unhealthy[i].Terminating) > severity(unhealthy[j].Status, unhealthy[j].Terminating)
	})
	sort.SliceStable(restarted, func(i, j int) bool { return restarted[i].LastRestart > restarted[j].LastRestart })
	return clusterHealth{
		healthScanned{len(pods), len(namespaces), complete}, summary,
		len(unhealthy), unhealthy[:min(unhealthyCap, len(unhealthy))],
		len(restarted), restarted[:min(restartedCap, len(restarted))], windowMinutes,
	}
}

func restartsOf(p *corev1.Pod) int64 {
	var n int64
	for _, c := range p.Status.ContainerStatuses {
		n += int64(c.RestartCount)
	}
	return n
}
