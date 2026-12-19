// Package watch is host-watch: once a minute it announces the hosts whose devops-vm-agent stopped
// heartbeating and, in the same thread, their recovery. silence.go holds the words; they come from what
// the agent holds itself (heartbeat ages, each host's last snapshot) because the moment this matters most
// is the moment Kubernetes cannot answer (2026-11-21..23: two of three control planes down, etcd without
// quorum, 66 h of silence).
package watch

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// WatchedHost is a host as the texts see it (TS WatchedHost). LastSeenSeconds is the age of its last heartbeat.
type WatchedHost struct {
	Name            string
	Node, Cluster   *string
	LastSeenSeconds float64
	Snapshot        map[string]any
}

// SilentEntry is a just-silent host with the time of its last heartbeat.
type SilentEntry struct {
	WatchedHost
	LastSeen time.Time
}

// Roles is what a host's last snapshot says it runs.
type Roles struct{ Etcd, ControlPlane bool }

// Quorum is etcd's state among one cluster's hosts.
type Quorum struct {
	Members       int
	Alive, Silent []string
	Has           bool
}

func label(h WatchedHost) string {
	if h.Node != nil {
		return *h.Node
	}
	return h.Name
}

func list(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = "`" + x + "`"
	}
	return strings.Join(q, ", ")
}

func clusterOf(c *string) string {
	if c == nil {
		return ""
	}
	return *c
}

func items(snap map[string]any, key string) []map[string]any {
	arr, _ := snap[key].([]any)
	var out []map[string]any
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// HostRoles reads etcd and the API server out of a host's own snapshot (TS hostRoles).
func HostRoles(snap map[string]any) Roles {
	var etcd, api bool
	for _, u := range items(snap, "units") {
		etcd = etcd || u["unit"] == "etcd.service"
	}
	for _, p := range items(snap, "processes") {
		etcd = etcd || p["name"] == "etcd"
		api = api || p["name"] == "kube-apiserver"
	}
	return Roles{Etcd: etcd, ControlPlane: etcd || api}
}

// Duration reads "66 h 57 min", "12 min", "45 s" (TS duration; Math.round is half-up).
func Duration(seconds float64) string {
	s := math.Max(0, math.Floor(seconds+0.5))
	if s < 60 {
		return fmt.Sprintf("%d s", int64(s))
	}
	m := int64(math.Floor(s/60 + 0.5))
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	if m%60 != 0 {
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	}
	return fmt.Sprintf("%d h", m/60)
}

// when is a Slack date token (the reader's time zone) with a UTC fallback.
func when(d time.Time) string {
	ms := d.UnixMilli()
	sec := ms / 1000
	if ms%1000 < 0 {
		sec--
	}
	return fmt.Sprintf("<!date^%d^{date_short_pretty} {time}|%s UTC>", sec, d.UTC().Format("2006-01-02 15:04"))
}

// ComputeQuorum is etcd's state among one cluster's hosts; nil when fewer than two members are known
// (TS quorum).
func ComputeQuorum(hosts []WatchedHost, silentSeconds float64) *Quorum {
	var members []WatchedHost
	for _, h := range hosts {
		if HostRoles(h.Snapshot).Etcd {
			members = append(members, h)
		}
	}
	if len(members) < 2 {
		return nil
	}
	q := &Quorum{Members: len(members), Alive: []string{}, Silent: []string{}}
	for _, h := range members {
		if h.LastSeenSeconds < silentSeconds {
			q.Alive = append(q.Alive, label(h))
		} else {
			q.Silent = append(q.Silent, label(h))
		}
	}
	q.Has = len(q.Alive) >= len(members)/2+1
	return q
}

func since(now, t time.Time) string { return Duration(float64(now.UnixMilli()-t.UnixMilli()) / 1000) }

// SilenceMessage is the announcement for hosts that just went silent, one per tick (TS silenceMessage).
// all is every host the agent knows, for the quorum and the "every host at once" reading.
func SilenceMessage(silent []SilentEntry, all []WatchedHost, silentSeconds float64, now time.Time) string {
	names, first, last := extent(silent)
	var lines []string
	if len(silent) == 1 {
		lines = append(lines, fmt.Sprintf("🔌 *%s stopped reporting* — its devops-vm-agent last heartbeated %s (%s ago).", names[0], when(first), since(now, first)))
	} else {
		lines = append(lines, fmt.Sprintf("🔌 *%d hosts stopped reporting* — %s, last heard %s (%s ago).", len(silent), list(names), when(first), since(now, first)))
	}
	everyone := len(all) >= 2
	for _, h := range all {
		everyone = everyone && h.LastSeenSeconds >= silentSeconds
	}
	if everyone {
		lines = append(lines, "• *Every* known host is silent — more likely the hosts cannot reach the agent's `/vm/` endpoint (Ingress, LAN IP) than all of them down at once.")
	} else {
		lines = append(lines, quorumLines(all, silentSeconds)...)
		if cp := controlPlanes(silent); len(cp) > 0 {
			lines = append(lines, fmt.Sprintf("• Control plane among them: %s.", list(cp)))
		}
		if gap := last.UnixMilli() - first.UnixMilli(); len(silent) >= 2 && gap <= 120_000 {
			lines = append(lines, fmt.Sprintf("• They went quiet within %s of each other — look at what they share (a hypervisor, a switch, power) before Kubernetes.", Duration(float64(gap)/1000)))
		}
	}
	lines = append(lines, "I'll post in this thread when each one reports again.")
	return strings.Join(lines, "\n")
}

// extent is the silent hosts' labels and the earliest and latest last heartbeat among them.
func extent(silent []SilentEntry) (names []string, first, last time.Time) {
	first, last = silent[0].LastSeen, silent[0].LastSeen
	for _, h := range silent {
		names = append(names, label(h.WatchedHost))
		if h.LastSeen.Before(first) {
			first = h.LastSeen
		}
		if h.LastSeen.After(last) {
			last = h.LastSeen
		}
	}
	return names, first, last
}

func controlPlanes(silent []SilentEntry) []string {
	var cp []string
	for _, h := range silent {
		if HostRoles(h.Snapshot).ControlPlane {
			cp = append(cp, label(h.WatchedHost))
		}
	}
	return cp
}

// quorumLines is one line per cluster (in the order first seen) that has a silent etcd member.
func quorumLines(all []WatchedHost, silentSeconds float64) []string {
	var order []string
	byCluster := map[string][]WatchedHost{}
	for _, h := range all {
		c := clusterOf(h.Cluster)
		if _, ok := byCluster[c]; !ok {
			order = append(order, c)
		}
		byCluster[c] = append(byCluster[c], h)
	}
	var lines []string
	for _, c := range order {
		q := ComputeQuorum(byCluster[c], silentSeconds)
		if q == nil || len(q.Silent) == 0 {
			continue
		}
		where := ""
		if c != "" {
			where = " in `" + c + "`"
		}
		if !q.Has {
			alive := ""
			if len(q.Alive) > 0 {
				alive = " (" + list(q.Alive) + ")"
			}
			lines = append(lines, fmt.Sprintf("• ⛔ *etcd has lost quorum*%s: %d of %d members reporting%s. "+
				"The Kubernetes API cannot answer until one of %s is back — expect controllers that need it (Flux, "+
				"kube-state-metrics, calico-kube-controllers) to restart in a loop and every `kube_*` alert to go quiet.",
				where, len(q.Alive), q.Members, alive, list(q.Silent)))
		} else {
			lines = append(lines, fmt.Sprintf("• ⚠️ etcd still has quorum%s (%d of %d reporting) — losing one more of %s takes the Kubernetes API down.",
				where, len(q.Alive), q.Members, list(q.Alive)))
		}
	}
	return lines
}

// RecoveredInfo is the host a recovery message is about.
type RecoveredInfo struct {
	Name          string
	Node, Cluster *string
	SilentSince   time.Time
}

// RecoveryMessage is the thread reply when a host reports again (TS recoveryMessage).
func RecoveryMessage(host RecoveredInfo, all []WatchedHost, silentSeconds float64, now time.Time) string {
	shown := host.Name
	if host.Node != nil {
		shown = *host.Node
	}
	lines := []string{fmt.Sprintf("✅ `%s` is reporting again after %s of silence.", shown, since(now, host.SilentSince))}
	var same []WatchedHost
	var me map[string]any
	found := false
	for _, h := range all {
		if clusterOf(h.Cluster) == clusterOf(host.Cluster) {
			same = append(same, h)
		}
		if !found && h.Name == host.Name {
			me, found = h.Snapshot, true
		}
	}
	if q := ComputeQuorum(same, silentSeconds); q != nil && HostRoles(me).Etcd {
		still := ""
		if len(q.Silent) > 0 {
			still = " — still silent: " + list(q.Silent)
		}
		if q.Has {
			lines = append(lines, fmt.Sprintf("etcd has quorum again (%d of %d reporting)%s.", len(q.Alive), q.Members, still))
		} else {
			lines = append(lines, fmt.Sprintf("etcd still has NO quorum (%d of %d reporting) — still silent: %s.", len(q.Alive), q.Members, list(q.Silent)))
		}
	}
	return strings.Join(lines, "\n")
}
