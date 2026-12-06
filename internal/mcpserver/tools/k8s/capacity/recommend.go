package capacity

import (
	"fmt"
	"slices"
	"sort"

	"github.com/nvlannasik/nightjar/internal/contracts/tools"
)

const (
	cpuHeadroom        = 1.15
	memHeadroom        = 1.2
	memLimitHeadroom   = 1.5
	overprovisionX     = 2 // reserving more than 2x the observed peak is worth a line
	throttleAlert      = 0.05
	oomMargin          = 0.9
	maxRecommendations = 40
	// idleCPUCores is CPU-only on purpose. A request-rate join reads stronger and is weaker: the
	// metric's label is the app's own `service`, not the workload name, and an uninstrumented
	// workload returns an empty vector, which looks exactly like "no traffic". Probes cost CPU, so a
	// probed pod is never at literal zero and anything serving real requests is far above 2m.
	idleCPUCores = 0.002
	// idleMinWindowHours: a day contains a nightly cycle; an hour of quiet means nothing at all.
	idleMinWindowHours = 24
)

// flagRank puts flags in the order an on-call cares about; a container sorts by its worst flag.
var flagRank = []string{"oom_killed", "oom_risk", "cpu_throttled", "memory_under_provisioned",
	"cpu_under_provisioned", "no_requests", "over_provisioned", "idle", "no_data"}

func rank(r tools.Recommendation) int {
	best := len(flagRank)
	for _, f := range r.Flags {
		if i := slices.Index(flagRank, f); i >= 0 && i < best {
			best = i
		}
	}
	return best
}

func optFmt(v *float64, f func(float64) string) *string {
	if v == nil {
		return nil
	}
	s := f(*v)
	return &s
}

func currentOf(c workloadContainer) tools.Current {
	return tools.Current{
		CPURequest: optFmt(c.CPURequest, fmtCPU), MemoryRequest: optFmt(c.MemRequest, fmtMem),
		CPULimit: optFmt(c.CPULimit, fmtCPU), MemoryLimit: optFmt(c.MemLimit, fmtMem),
	}
}

func oomNote(limit float64) string {
	return fmt.Sprintf("OOMKilled at its %s limit. A working set cannot be observed above the limit that "+
		"kills it, so any peak read here understates what the container needs. recommended.memoryLimit is "+
		"that limit raised by the larger of x%v and +%s — a first "+
		"step, not a measured peak. If the limit was recently LOWERED, the value it ran on before is the "+
		"known-good one.", fmtMem(limit), oomBumpRatio, fmtMem(oomMinBumpBytes))
}

func orZero(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// noData is a container with no cAdvisor sample: no invented recommendation, except the one number
// that needs no sample, for a container killed before its first scrape.
func noData(c workloadContainer, flags []string, killed *float64, note string) tools.Recommendation {
	r := tools.Recommendation{Kind: c.Kind, Namespace: c.Namespace, Workload: c.Workload, Container: c.Container,
		Replicas: c.Replicas, Current: currentOf(c)}
	r.Flags = append([]string{}, flags...)
	if killed != nil {
		r.Flags = append(r.Flags, tools.FlagOOMKilled)
	}
	r.Flags = append(r.Flags, "no_data")
	if killed != nil {
		r.Recommended = &tools.Recommended{MemoryLimit: fmtMem(oomFloor(*killed))}
	}
	r.Observed = tools.Observed{
		Note:       "no cadvisor samples in the window — scaled to zero, created after the window started, or not scraped",
		MemoryNote: note,
	}
	return r
}

// judge is the whole judgement of the tool for one container that has samples.
func judge(c workloadContainer, u usage, flags []string, killed *float64, note string, idleEligible bool) tools.Recommendation {
	cpu, mem, throttle := orZero(u.CPUCores), orZero(u.MemBytes), orZero(u.ThrottleRatio)
	if killed != nil {
		flags = append(flags, tools.FlagOOMKilled)
	}
	if throttle > throttleAlert && c.CPULimit != nil {
		flags = append(flags, "cpu_throttled")
	}
	if c.MemLimit != nil && mem > *c.MemLimit*oomMargin {
		flags = append(flags, "oom_risk")
	}
	if c.CPURequest != nil && cpu > *c.CPURequest {
		flags = append(flags, "cpu_under_provisioned")
	}
	if c.MemRequest != nil && mem > *c.MemRequest {
		flags = append(flags, "memory_under_provisioned")
	}
	if (c.CPURequest != nil && cpu > 0 && *c.CPURequest > cpu*overprovisionX) || (c.MemRequest != nil && mem > 0 && *c.MemRequest > mem*overprovisionX) {
		flags = append(flags, "over_provisioned")
	}
	// replicas > 0 is load-bearing: a workload already at zero is already quarantined. Nor one the
	// kernel keeps killing: between kills it burns no CPU, and it is failing, not idle.
	if idleEligible && c.Replicas > 0 && cpu < idleCPUCores && killed == nil {
		flags = append(flags, "idle")
	}
	if len(flags) == 0 {
		flags = []string{"ok"}
	}
	// float64() blocks arm64 FMA fusion: see quantity.go.
	cpuReq, memReq := float64(cpu*cpuHeadroom), float64(mem*memHeadroom)
	memLim := mem * memLimitHeadroom
	if killed != nil {
		memLim = max(memLim, oomFloor(*killed))
	}
	rec := &tools.Recommended{CPURequest: fmtCPU(cpuReq), MemoryRequest: fmtMem(memReq), MemoryLimit: fmtMem(memLim)}
	// A CPU limit is only recommended where one exists: adding one to a container that runs without
	// it introduces throttling that was never there.
	if c.CPULimit != nil {
		rec.CPULimit = fmtCPU(max(*c.CPULimit, cpu*2))
	}
	// float64() blocks arm64 FMA fusion: see quantity.go.
	pctThrottle := jsRound(float64(throttle*1000)) / 10
	return tools.Recommendation{
		Kind: c.Kind, Namespace: c.Namespace, Workload: c.Workload, Container: c.Container, Replicas: c.Replicas,
		Flags: flags, Current: currentOf(c),
		Observed:    tools.Observed{CPUP95: fmtCPU(cpu), MemoryPeak: fmtMem(mem), CPUThrottlePct: &pctThrottle, MemoryNote: note},
		Recommended: rec,
		Savings: &tools.Savings{
			CPUCores:    max(0, (orZero(c.CPURequest)-cpuReq)*float64(c.Replicas)),
			MemoryBytes: max(0, (orZero(c.MemRequest)-memReq)*float64(c.Replicas)),
		},
	}
}

// buildRecommendations is the tool's whole judgement. hours is the window length: below
// idleMinWindowHours no container is called idle.
func buildRecommendations(containers []workloadContainer, usages map[string]usage, hours float64) tools.Rightsizing {
	items := []tools.Recommendation{}
	withData := 0
	for _, c := range containers {
		u, seen := usages[ckey(c)]
		flags := []string{}
		if c.CPURequest == nil && c.MemRequest == nil {
			flags = append(flags, "no_requests")
		}
		// Read from the pods, not from Prometheus, so it holds with or without samples.
		var killed *float64
		note := ""
		if c.OOMKilled && c.MemLimit != nil {
			killed, note = c.MemLimit, oomNote(*c.MemLimit)
		}
		if !seen || (u.CPUCores == nil && u.MemBytes == nil) {
			items = append(items, noData(c, flags, killed, note))
			continue
		}
		withData++
		items = append(items, judge(c, u, flags, killed, note, hours >= idleMinWindowHours))
	}
	sort.SliceStable(items, func(i, j int) bool {
		if ri, rj := rank(items[i]), rank(items[j]); ri != rj {
			return ri < rj
		}
		return savedCPU(items[i]) > savedCPU(items[j])
	})
	var cpuTotal, memTotal float64
	for _, i := range items {
		cpuTotal += savedCPU(i)
		if i.Savings != nil {
			memTotal += i.Savings.MemoryBytes
		}
	}
	shown := items[:min(len(items), maxRecommendations)]
	return tools.Rightsizing{
		Scanned:                 tools.Scanned{Containers: len(containers), WithMetrics: withData},
		PotentialRequestSavings: tools.PotentialSavings{CPU: fmtCPU(cpuTotal), Memory: fmtMem(memTotal)},
		RecommendationsTotal:    len(items),
		Recommendations:         shown,
		// LAST on purpose: the agent compacts a result over 8000 chars by dropping the middle, and its
		// quarantine gate fails closed on a missing key.
		IdleWorkloads: idleWorkloadsOf(items),
	}
}

func savedCPU(r tools.Recommendation) float64 {
	if r.Savings == nil {
		return 0
	}
	return r.Savings.CPUCores
}

// idleWorkloadsOf rolls the per-container `idle` flag up to the workload, because scaling is a
// workload-level action. EVERY container must have data and be idle: one idle container beside an
// unmeasured one is half-measured, and the missing half is where the traffic would show.
func idleWorkloadsOf(items []tools.Recommendation) []tools.IdleWorkload {
	var order []string
	groups := map[string][]tools.Recommendation{}
	for _, r := range items {
		k := r.Namespace + "/" + r.Kind + "/" + r.Workload
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	out := []tools.IdleWorkload{}
	for _, k := range order {
		g := groups[k]
		if !allIdle(g) {
			continue
		}
		out = append(out, tools.IdleWorkload{Key: k, Kind: g[0].Kind, Namespace: g[0].Namespace, Workload: g[0].Workload,
			Replicas: g[0].Replicas, CPUP95Below: num(idleCPUCores*1000) + "m"})
	}
	// localeCompare in TypeScript; ICU and byte order agree on DNS-1123 names (lowercase, - . /).
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Namespace+"/"+out[i].Workload < out[j].Namespace+"/"+out[j].Workload
	})
	return out
}

func allIdle(g []tools.Recommendation) bool {
	for _, r := range g {
		if slices.Contains(r.Flags, "no_data") || !slices.Contains(r.Flags, "idle") {
			return false
		}
	}
	return true
}
