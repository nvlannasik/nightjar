package capacity

import (
	"sort"
	"strings"
)

// workloadContainer is one container of a Deployment/StatefulSet/DaemonSet and its configured sizing.
type workloadContainer struct {
	Kind, Namespace, Workload, Container string
	Replicas                             int
	CPURequest, MemRequest               *float64
	CPULimit, MemLimit                   *float64
	// OOMKilled: the kernel killed this container at a memory limit no lower than MemLimit.
	OOMKilled bool
}

// usage is what Prometheus saw for one container; nil is "no sample", distinct from 0.
type usage struct{ CPUCores, MemBytes, ThrottleRatio *float64 }

// seriesSet is "namespace/pod/container" -> value.
type seriesSet map[string]float64

type metrics struct{ cpu, mem, throttle seriesSet }

func ckey(c workloadContainer) string {
	return c.Namespace + "/" + c.Kind + "/" + c.Workload + "/" + c.Container
}

// workloadNames lists each namespace's workload names longest first, so `orders-api-7c9d4-x2k`
// belongs to `orders-api` and not to `orders`. Deliberately not an ownerReferences walk: that is
// one extra API list per pod to resolve a name the naming convention already encodes.
func workloadNames(containers []workloadContainer) map[string][]string {
	out := map[string][]string{}
	for _, c := range containers {
		if !contains(out[c.Namespace], c.Workload) {
			out[c.Namespace] = append(out[c.Namespace], c.Workload)
		}
	}
	for _, list := range out {
		sort.SliceStable(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ownerOf is the first workload name (longest first) a pod name equals or extends with "-".
func ownerOf(names []string, pod string) string {
	for _, n := range names {
		if pod == n || strings.HasPrefix(pod, n+"-") {
			return n
		}
	}
	return ""
}

func maxPtr(cur *float64, v float64) *float64 {
	if cur != nil && *cur > v {
		return cur
	}
	return &v
}

// aggregateUsage maps each series to its container by the longest-name rule. Across replicas it
// keeps the max: sizing a container for its busiest pod is the only safe direction.
func aggregateUsage(containers []workloadContainer, m metrics) map[string]usage {
	names := workloadNames(containers)
	owners := map[string]bool{}
	kinds := map[string][]string{} // "ns/workload" -> kinds (a name can be reused)
	for _, c := range containers {
		owners[ckey(c)] = true
		k := c.Namespace + "/" + c.Workload
		if !contains(kinds[k], c.Kind) {
			kinds[k] = append(kinds[k], c.Kind)
		}
	}
	out := map[string]usage{}
	merge := func(series string, v float64, set func(*usage, float64)) {
		parts := strings.SplitN(series, "/", 3)
		ns, pod, container := parts[0], parts[1], parts[2]
		w := ownerOf(names[ns], pod)
		if w == "" {
			return
		}
		for _, kind := range kinds[ns+"/"+w] {
			k := ns + "/" + kind + "/" + w + "/" + container
			if owners[k] {
				u := out[k]
				set(&u, v)
				out[k] = u
			}
		}
	}
	for s, v := range m.cpu {
		merge(s, v, func(u *usage, v float64) { u.CPUCores = maxPtr(u.CPUCores, v) })
	}
	for s, v := range m.mem {
		merge(s, v, func(u *usage, v float64) { u.MemBytes = maxPtr(u.MemBytes, v) })
	}
	for s, v := range m.throttle {
		merge(s, v, func(u *usage, v float64) { u.ThrottleRatio = maxPtr(u.ThrottleRatio, v) })
	}
	return out
}

type queries struct{ cpu, mem, throttle string }

// usageQueries are the three per-container queries. `max by`, never `sum by`, for usage: one
// container's usage is one number however many series carry it, and a cluster that scrapes cAdvisor
// twice (measured 2026-09-28) doubles every summed CPU figure. The throttle ratio keeps `sum`:
// its two halves double together.
func usageQueries(s, window string) queries {
	return queries{
		cpu: "quantile_over_time(0.95, max by (namespace, pod, container) (rate(container_cpu_usage_seconds_total{" + s + "}[5m]))[" + window + ":5m])",
		mem: "max by (namespace, pod, container) (max_over_time(container_memory_working_set_bytes{" + s + "}[" + window + "]))",
		throttle: "sum by (namespace, pod, container) (rate(container_cpu_cfs_throttled_periods_total{" + s + "}[" + window + "])) " +
			"/ sum by (namespace, pod, container) (rate(container_cpu_cfs_periods_total{" + s + "}[" + window + "]) > 0)",
	}
}

// windowHours converts `24h` / `90m` / `7d`; the input is already validated, so it cannot fail.
func windowHours(window string) float64 {
	n := 0.0
	for _, r := range window[:len(window)-1] {
		n = n*10 + float64(r-'0')
	}
	switch window[len(window)-1] {
	case 'd':
		return n * 24
	case 'm':
		return n / 60
	}
	return n
}
