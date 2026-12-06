package capacity

import "strings"

// What a memory limit is raised to after the kernel killed the container AT it. `peak x 1.5` is
// wrong for exactly this container: a working set cannot be observed above the limit that kills
// it (bench A02, 2026-11-12: killed at 128Mi, peak read 92Mi, recommended 138Mi, which the agent
// proposed). So it is sized from the LIMIT by the VPA's rule for the same event (oom-bump-up-ratio
// 1.2, oom-min-bump-up 100Mi): the larger of the two.
const (
	oomBumpRatio    = 1.2
	oomMinBumpBytes = 100 * 1024 * 1024
)

func oomFloor(memLimit float64) float64 {
	return max(memLimit*oomBumpRatio, memLimit+oomMinBumpBytes)
}

type podMeta struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type oomContainer struct {
	Name      string    `json:"name"`
	Resources resources `json:"resources"`
}

type terminated struct {
	Reason string `json:"reason"`
}

type termState struct {
	Terminated *terminated `json:"terminated"`
}

type oomStatus struct {
	Name      string    `json:"name"`
	State     termState `json:"state"`
	LastState termState `json:"lastState"`
}

type oomPodStatus struct {
	ContainerStatuses []oomStatus `json:"containerStatuses"`
}

type oomPod struct {
	Metadata podMeta `json:"metadata"`
	Spec     struct {
		Containers []oomContainer `json:"containers"`
	} `json:"spec"`
	Status oomPodStatus `json:"status"`
}

func (s termState) killed() bool { return s.Terminated != nil && s.Terminated.Reason == "OOMKilled" }

// killedAt is "ns/pod/container" -> the limits (nil = unparseable) it was killed at.
func killedAt(pods []oomPod) map[[3]string][]*float64 {
	killed := map[[3]string][]*float64{}
	for _, p := range pods {
		if p.Metadata.Namespace == "" || p.Metadata.Name == "" {
			continue
		}
		for _, st := range p.Status.ContainerStatuses {
			if st.Name == "" || !(st.State.killed() || st.LastState.killed()) {
				continue
			}
			var limit *float64
			for _, c := range p.Spec.Containers {
				if c.Name == st.Name {
					limit = parseMem(c.Resources.Limits["memory"])
					break
				}
			}
			k := [3]string{p.Metadata.Namespace, p.Metadata.Name, st.Name}
			killed[k] = append(killed[k], limit)
		}
	}
	return killed
}

// markOomKilled marks the containers a pod of theirs shows as OOMKilled (current or previous
// instance), by the same longest-name rule aggregateUsage maps series with. Only a kill at a limit
// AT LEAST the workload's current one counts: during a rollout that raises the limit, the old
// ReplicaSet's pod still carries its kill at the old, lower limit, which says nothing about the new.
func markOomKilled(containers []workloadContainer, pods []oomPod) []workloadContainer {
	killed := killedAt(pods)
	if len(killed) == 0 {
		return containers
	}
	names := workloadNames(containers)
	marked := map[string]bool{} // "ns/workload/container"
	for k, limits := range killed {
		ns, pod, container := k[0], k[1], k[2]
		w := ownerOf(names[ns], pod)
		if w == "" {
			continue
		}
		for _, c := range containers {
			if c.Namespace != ns || c.Workload != w || c.Container != container || c.MemLimit == nil {
				continue
			}
			for _, l := range limits {
				if l == nil || *l >= *c.MemLimit {
					marked[strings.Join([]string{ns, w, container}, "/")] = true
				}
			}
		}
	}
	out := make([]workloadContainer, len(containers))
	for i, c := range containers {
		out[i] = c
		out[i].OOMKilled = c.OOMKilled || marked[c.Namespace+"/"+c.Workload+"/"+c.Container]
	}
	return out
}
