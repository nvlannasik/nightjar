package capacity

import "sort"

type podRow struct {
	Namespace        string  `json:"namespace"`
	Pod              string  `json:"pod"`
	QOS              string  `json:"qos,omitempty"`
	Phase            string  `json:"phase,omitempty"`
	Ready            bool    `json:"ready"`
	Restarts         int     `json:"restarts"`
	CPURequest       string  `json:"cpuRequest"`
	MemoryRequest    string  `json:"memoryRequest"`
	MemoryLimit      string  `json:"memoryLimit"`
	MemoryWorkingSet *string `json:"memoryWorkingSet"`
}

type nodeAllocatable struct {
	CPU    *string `json:"cpu"`
	Memory *string `json:"memory"`
}

type nodeAllocated struct {
	CPURequests       string   `json:"cpuRequests"`
	CPURequestsPct    *float64 `json:"cpuRequestsPct"`
	MemoryRequests    string   `json:"memoryRequests"`
	MemoryRequestsPct *float64 `json:"memoryRequestsPct"`
	MemoryLimits      string   `json:"memoryLimits"`
	MemoryLimitsPct   *float64 `json:"memoryLimitsPct"`
}

type nodeUsageOut struct {
	MemoryTotal     *string  `json:"memoryTotal"`
	MemoryAvailable *string  `json:"memoryAvailable"`
	MemoryUsed      *string  `json:"memoryUsed"`
	MemoryUsedPct   *float64 `json:"memoryUsedPct"`
	PodsWorkingSet  *string  `json:"podsWorkingSet"`
	PodsHeadroom    *string  `json:"podsHeadroom"`
	RootFsSize      *string  `json:"rootFsSize"`
	RootFsAvailable *string  `json:"rootFsAvailable"`
	RootFsUsedPct   *float64 `json:"rootFsUsedPct"`
	Unavailable     []string `json:"unavailable,omitempty"`
}

// nodePodsResult is the tool's answer; Incomplete is appended last when the pod listing hit its ceiling.
type nodePodsResult struct {
	Node        string          `json:"node"`
	Allocatable nodeAllocatable `json:"allocatable"`
	// What the scheduler has promised away (kubectl describe node's "Allocated resources").
	Allocated nodeAllocated `json:"allocated"`
	// What is really in use, from node-exporter: distinct from the promises above.
	Usage     nodeUsageOut `json:"usage"`
	PodsTotal int          `json:"podsTotal"`
	// The victims, which the pod list below leaves out (phase Failed). Not the cause: see Note.
	Evicted []evictedPod `json:"evicted"`
	Pods    []podRow     `json:"pods"`
	Note    string       `json:"note"`
	// Incomplete is set only when the listing was partial.
	Incomplete string `json:"incomplete,omitempty"`
}

const nodePodsNote = "memoryWorkingSet is live usage (cAdvisor); memoryRequest/Limit are the spec. Under MemoryPressure the kubelet evicts " +
	"BestEffort pods first, then Burstable pods using the most above their request — the victim is chosen by QoS and " +
	"overage, so the pod that died is not necessarily the one using the memory."

type sizedRow struct {
	podRow
	ws, cpu, memReq, memLim float64
}

func sumOf(xs []*float64) float64 {
	t := 0.0
	for _, x := range xs {
		if x != nil {
			t += *x
		}
	}
	return t
}

func sizeRow(p podLike, ws map[string]float64) sizedRow {
	var cpus, reqs, lims []*float64
	allLimited := true
	for _, c := range p.Spec.Containers {
		cpus = append(cpus, parseCPU(c.Resources.Requests["cpu"]))
		reqs = append(reqs, parseMem(c.Resources.Requests["memory"]))
		l := parseMem(c.Resources.Limits["memory"])
		lims = append(lims, l)
		allLimited = allLimited && l != nil
	}
	cpu, memReq := sumOf(cpus), sumOf(reqs)
	// A container without a memory limit makes the pod's limit unbounded, not the sum of the rest.
	memLim, limText := 0.0, "none"
	if allLimited {
		memLim = sumOf(lims)
		limText = miOf(memLim)
	}
	r := sizedRow{ws: -1, cpu: cpu, memReq: memReq, memLim: memLim}
	var wsText *string
	if v, ok := ws[p.Metadata.Namespace+"/"+p.Metadata.Name]; ok {
		r.ws, wsText = v, mi(&v)
	}
	restarts := 0
	ready := len(p.Status.ContainerStatuses) > 0
	for _, s := range p.Status.ContainerStatuses {
		restarts += s.RestartCount
		ready = ready && s.Ready
	}
	r.podRow = podRow{Namespace: p.Metadata.Namespace, Pod: p.Metadata.Name, QOS: p.Status.QOSClass, Phase: p.Status.Phase,
		Ready: ready, Restarts: restarts, CPURequest: milliOf(cpu), MemoryRequest: miOf(memReq), MemoryLimit: limText,
		MemoryWorkingSet: wsText}
	return r
}

func fixedGi(b float64) *string {
	s := toFixed1(b/1073741824) + "Gi"
	return &s
}

func truthy(p *float64) bool { return p != nil && *p != 0 }

// usageOut states what node-exporter said, and null where it said nothing.
func usageOut(u nodeUsage, rows []sizedRow, allocMem *float64) nodeUsageOut {
	out := nodeUsageOut{MemoryTotal: mi(u.memoryTotal), MemoryAvailable: mi(u.memoryAvailable), Unavailable: u.unavailable}
	if truthy(u.memoryTotal) && u.memoryAvailable != nil {
		used := *u.memoryTotal - *u.memoryAvailable
		// Stated, not left to subtraction: a small model read memoryTotal as the usage (2026-11-17).
		out.MemoryUsed, out.MemoryUsedPct = mi(&used), pct(used, u.memoryTotal)
	}
	// Sum over the live pods with a sample; null when no sample came back at all (never zero). The
	// kubelet's SECOND MemoryPressure signal: pods within the eviction threshold of allocatable,
	// whatever is free on the host (master2-vm 2026-11-18: 94Mi left, ~400Mi free).
	sampled, total := 0, 0.0
	for _, r := range rows {
		if r.ws >= 0 {
			sampled++
			total += r.ws
		}
	}
	if sampled > 0 {
		out.PodsWorkingSet = mi(&total)
		if truthy(allocMem) {
			head := *allocMem - total
			out.PodsHeadroom = mi(&head)
		}
	}
	if truthy(u.rootFsSize) {
		out.RootFsSize = fixedGi(*u.rootFsSize)
	}
	if u.rootFsAvailable != nil {
		out.RootFsAvailable = fixedGi(*u.rootFsAvailable)
	}
	if truthy(u.rootFsSize) && u.rootFsAvailable != nil {
		out.RootFsUsedPct = pct(*u.rootFsSize-*u.rootFsAvailable, u.rootFsSize)
	}
	return out
}

// buildNodePods is the whole judgement of the tool.
func buildNodePods(n nodeInfo, pods []podLike, u nodeUsage) nodePodsResult {
	allocCPU, allocMem := parseCPU(n.allocatable["cpu"]), parseMem(n.allocatable["memory"])
	rows := []sizedRow{}
	for _, p := range pods {
		if p.Status.Phase != "Succeeded" && p.Status.Phase != "Failed" {
			rows = append(rows, sizeRow(p, u.podWorkingSet))
		}
	}
	// Busiest first by working set, then by memory request for pods with no sample.
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].ws != rows[j].ws {
			return rows[i].ws > rows[j].ws
		}
		return rows[i].memReq > rows[j].memReq
	})
	var cpuReq, memReq, memLim float64
	for _, r := range rows {
		cpuReq, memReq, memLim = cpuReq+r.cpu, memReq+r.memReq, memLim+r.memLim
	}
	shown := make([]podRow, 0, min(len(rows), maxPods))
	for _, r := range rows[:min(len(rows), maxPods)] {
		shown = append(shown, r.podRow)
	}
	return nodePodsResult{
		Node:        n.name,
		Allocatable: nodeAllocatable{CPU: milli(allocCPU), Memory: mi(allocMem)},
		Allocated: nodeAllocated{CPURequests: milliOf(cpuReq), CPURequestsPct: pct(cpuReq, allocCPU), MemoryRequests: miOf(memReq),
			MemoryRequestsPct: pct(memReq, allocMem), MemoryLimits: miOf(memLim), MemoryLimitsPct: pct(memLim, allocMem)},
		Usage:     usageOut(u, rows, allocMem),
		PodsTotal: len(rows),
		Evicted:   evictedOf(pods),
		Pods:      shown,
		Note:      nodePodsNote,
	}
}
