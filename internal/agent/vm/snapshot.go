package vm

import (
	"fmt"
)

// staleSeconds is how old a snapshot may be before the model is told it is from before the host went quiet.
const staleSeconds = 180

// HostPlace is where a reporting host sits (TS HostPlace). A nil Cluster reads as the local cluster
// (a standalone VM or an older agent); a nil Node means the host's own name is its node name.
type HostPlace struct {
	Cluster *string
	Node    *string
}

// SnapshotCandidate is a reporting host with its latest snapshot (TS SnapshotCandidate). A nil
// Snapshot or AgeSeconds means the host never sent one.
type SnapshotCandidate struct {
	HostPlace
	Name       string
	Snapshot   map[string]any
	AgeSeconds *int
	Version    *string
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	}
	return true
}

// mi is TS's `mi(bytes: unknown): string | undefined`.
func mi(v any) (string, bool) {
	if f, ok := num(v); ok {
		return Mi(f), true
	}
	return "", false
}

// miOr is `${mi(v)}` inside a template literal: undefined prints as "undefined".
func miOr(v any) string {
	if s, ok := mi(v); ok {
		return s
	}
	return "undefined"
}

func miPut(m map[string]any, k string, v any) {
	if s, ok := mi(v); ok {
		m[k] = s
	}
}

func memoryOf(mem map[string]any) map[string]any {
	out := map[string]any{"swap": "none"}
	miPut(out, "total", mem["totalBytes"])
	if t, ok := num(mem["totalBytes"]); ok {
		if a, ok := num(mem["availableBytes"]); ok {
			// Stated, not left to subtraction: a small model read `total` as the usage (2026-11-17).
			out["used"] = Mi(t - a)
		}
	}
	miPut(out, "available", mem["availableBytes"])
	miPut(out, "anonymous", mem["anonBytes"])
	miPut(out, "pageCache", mem["cachedBytes"])
	if truthy(mem["swapTotalBytes"]) {
		out["swap"] = miOr(mem["swapTotalBytes"]) + " (free " + miOr(mem["swapFreeBytes"]) + ")"
	}
	return out
}

func unitsOf(units []any) ([]any, string) {
	rows := make([]any, len(units))
	var total float64
	for i, e := range units {
		u, _ := e.(map[string]any)
		row := map[string]any{}
		if v, ok := u["unit"]; ok {
			row["unit"] = v
		}
		miPut(row, "memory", u["memoryBytes"])
		rows[i] = row
		if b, ok := num(u["memoryBytes"]); ok {
			total += b
		}
	}
	return rows, Mi(total)
}

func procsOf(procs []any) []any {
	rows := make([]any, len(procs))
	for i, e := range procs {
		p, _ := e.(map[string]any)
		row := map[string]any{}
		for _, k := range []string{"name", "pid"} {
			if v, ok := p[k]; ok {
				row[k] = v
			}
		}
		miPut(row, "rss", p["rssBytes"])
		switch u := p["unit"]; {
		case u == "kubepods":
			row["where"] = "pod"
		case u == nil:
			row["where"] = "unknown"
		default:
			row["where"] = u
		}
		rows[i] = row
	}
	return rows
}

// ShapeSnapshot is the stored snapshot in the shape the model reads: Mi strings instead of raw bytes,
// plus what is easy to misread (TS shapeSnapshot). An empty version is the TS null.
func ShapeSnapshot(node string, snap map[string]any, ageSeconds int, version string) map[string]any {
	out := map[string]any{"node": node, "ageSeconds": ageSeconds, "agentVersion": nil}
	if version != "" {
		out["agentVersion"] = version
	}
	if ageSeconds > staleSeconds {
		out["stale"] = fmt.Sprintf("this snapshot is %ds old — the node or its agent stopped reporting; these numbers are from before that", ageSeconds)
	}
	if truthy(snap["memory"]) {
		mem, _ := snap["memory"].(map[string]any)
		out["memory"] = memoryOf(mem)
	}
	if v, ok := num(snap["kubepodsMemoryBytes"]); ok {
		out["allPods"] = Mi(v)
	}
	if units, _ := snap["units"].([]any); len(units) > 0 {
		out["systemdServices"], out["systemdServicesTotal"] = unitsOf(units)
	}
	if procs, _ := snap["processes"].([]any); len(procs) > 0 {
		out["processes"] = procsOf(procs)
		if v, ok := snap["processCount"]; ok {
			out["processCount"] = v
		}
	}
	if l, ok := snap["load"].([]any); ok {
		out["load"] = l
	}
	if v, ok := num(snap["uptimeSeconds"]); ok {
		out["uptimeHours"] = JSRound(v/360) / 10
	}
	if disk, _ := snap["rootDisk"].(map[string]any); truthy(disk["totalBytes"]) {
		total, _ := num(disk["totalBytes"])
		avail, _ := num(disk["availableBytes"])
		d := map[string]any{"total": Mi(total), "usedPercent": JSRound((1 - avail/total) * 100)}
		miPut(d, "available", disk["availableBytes"])
		out["rootDisk"] = d
	}
	out["notes"] = []string{
		"processes[].rss is resident memory of one process; a process whose `where` is a .service runs OUTSIDE Kubernetes and appears in no pod listing",
		"systemdServices[].memory and allPods are cgroup memory and INCLUDE page cache (containerd's often looks large from cached image layers); anonymous is what cannot be reclaimed",
		"memory.available is what the kernel can still give; with swap `none`, low available means the kubelet's eviction threshold is close",
	}
	return out
}

// PickHost is which reporting host a node name means. A host that names its cluster (vm-agent 4+)
// must match the cluster asked for; one that names none stands for the LOCAL cluster or for no
// cluster. Two left over is ambiguous, never a guess: the same node name in two clusters would
// otherwise read one cluster's etcd into the other's incident. Empty cluster is unbound; empty local is unknown.
// It returns nil, nil when nothing matches.
func PickHost(cands []SnapshotCandidate, node, cluster, local string) (host *SnapshotCandidate, ambiguous []SnapshotCandidate) {
	var named []SnapshotCandidate
	for _, c := range cands {
		own := c.Name
		if c.Node != nil {
			own = *c.Node
		}
		if own == node || c.Name == node {
			named = append(named, c)
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	if cluster == "" {
		return one(named)
	}
	var exact, unplaced []SnapshotCandidate
	for _, c := range named {
		switch {
		case c.Cluster != nil && *c.Cluster == cluster:
			exact = append(exact, c)
		case c.Cluster == nil && cluster == local:
			unplaced = append(unplaced, c)
		}
	}
	if len(exact) > 0 {
		return one(exact)
	}
	return one(unplaced)
}

func one(cs []SnapshotCandidate) (*SnapshotCandidate, []SnapshotCandidate) {
	switch len(cs) {
	case 0:
		return nil, nil
	case 1:
		return &cs[0], nil
	}
	return nil, cs
}
