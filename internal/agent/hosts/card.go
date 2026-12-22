package hosts

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// staleSeconds: a snapshot older than this is from before the host or its agent went quiet.
const staleSeconds = 180

const gib = 1073741824.0

func headroomTone(v int) Tone {
	switch {
	case v < 100:
		return ToneCritical
	case v < 200:
		return ToneWarning
	}
	return ToneOK
}

func diskTone(pct int) Tone {
	switch {
	case pct >= 85:
		return ToneCritical
	case pct >= 75:
		return ToneWarning
	}
	return ToneOK
}

// hostHalf is what the snapshot says about the machine itself; nil without a snapshot that has memory.
func hostHalf(h *vm.VMHostRow) *Machine {
	if h == nil || h.Snapshot == nil {
		return nil
	}
	s := h.Snapshot
	rawMem, has := s["memory"]
	if !has || !truthy(rawMem) {
		return nil
	}
	mem := asMap(rawMem)
	m := &Machine{
		AgeSeconds: h.LastSeenSeconds, TotalMi: mi(mem["totalBytes"]), AvailableMi: mi(mem["availableBytes"]),
		AnonMi: mi(mem["anonBytes"]), CacheMi: mi(mem["cachedBytes"]), Swap: "none", Load: []float64{},
		Stale: h.SnapshotAgeSeconds == nil || *h.SnapshotAgeSeconds > staleSeconds, Disk: diskOf(asMap(s["rootDisk"])),
		Services: servicesOf(s), Processes: processesOf(s),
	}
	if h.SnapshotAgeSeconds != nil {
		m.AgeSeconds = *h.SnapshotAgeSeconds
	}
	if t, _ := num(mem["swapTotalBytes"]); t != 0 {
		m.Swap = fmt.Sprintf("%dMi (free %dMi)", mi(t), mi(mem["swapFreeBytes"]))
	}
	if _, ok := num(s["kubepodsMemoryBytes"]); ok {
		p := mi(s["kubepodsMemoryBytes"])
		m.AllPodsMi = &p
	}
	for _, e := range list(s["load"]) {
		if f, ok := jsNumber(e); ok {
			m.Load = append(m.Load, f)
		}
	}
	if u, ok := num(s["uptimeSeconds"]); ok {
		hours := vm.JSRound(u/360) / 10
		m.UptimeHours = &hours
	}
	return m
}

func diskOf(d map[string]any) *Disk {
	total, _ := num(d["totalBytes"])
	if total == 0 {
		return nil
	}
	avail, _ := num(d["availableBytes"])
	pct := int(vm.JSRound((1 - avail/total) * 100))
	return &Disk{TotalGi: vm.JSRound(total/gib*10) / 10, AvailableGi: vm.JSRound(avail/gib*10) / 10, UsedPct: pct, Tone: diskTone(pct)}
}

func servicesOf(s map[string]any) []Service {
	out := []Service{}
	for _, e := range list(s["units"]) {
		u := asMap(e)
		out = append(out, Service{Unit: text(u, "unit"), Mi: mi(u["memoryBytes"])})
	}
	return out
}

func processesOf(s map[string]any) []Process {
	out := []Process{}
	for _, e := range list(s["processes"]) {
		p := asMap(e)
		pid, _ := num(p["pid"])
		where := "—"
		switch unit := p["unit"]; {
		case unit == "kubepods":
			where = "pod"
		case truthy(unit):
			where = jsstr.String(unit)
		}
		out = append(out, Process{Name: text(p, "name"), PID: int(pid), Mi: mi(p["rssBytes"]), Where: where})
	}
	return out
}

// podProcs is the RSS of the processes in pods whose name starts with prefix.
func (m *Machine) podProcs(prefix string) (sum int) {
	for _, x := range m.Processes {
		if x.Where == "pod" && strings.HasPrefix(x.Name, prefix) {
			sum += x.Mi
		}
	}
	return sum
}

// etcd is etcd's memory: its systemd unit's, else the RSS of an etcd process that is not in a pod.
func (m *Machine) etcd() int {
	if e := m.service("etcd.service"); e != 0 {
		return e
	}
	var sum int
	for _, x := range m.Processes {
		if x.Name == "etcd" && x.Where != "pod" {
			sum += x.Mi
		}
	}
	return sum
}

func (m *Machine) service(unit string) int {
	for _, s := range m.Services {
		if s.Unit == unit {
			return s.Mi
		}
	}
	return 0
}

// budgetOf splits the machine's memory from the pods up: the control plane's own pods, the rest of the pods,
// etcd, the runtime, the OS and what is left. Each part is clamped at zero: the two halves are read a few
// seconds apart from different counters, so the arithmetic can come out a little negative.
func budgetOf(h *Machine, p *Pods) *Budget {
	apiserver, controller, etcd := h.podProcs("kube-apiserver"), h.podProcs("kube-controller"), h.etcd()
	runtime := h.service("containerd.service") + h.service("kubelet.service")
	used := max(0, h.TotalMi-h.AvailableMi)
	all := []BudgetPart{
		{"apiserver", "kube-apiserver", apiserver}, {"controller", "controller-manager", controller},
		{"pods", "other pods", max(0, p.WorkingSetMi-apiserver-controller)}, {"etcd", "etcd (systemd)", etcd},
		{"runtime", "containerd + kubelet", runtime}, {"os", "OS & other", max(0, used-p.WorkingSetMi-etcd-runtime)},
		{"free", "available", h.AvailableMi},
	}
	b := &Budget{Parts: []BudgetPart{}, TotalMi: h.TotalMi, AllocatableMi: p.AllocatableMi}
	for _, x := range all {
		if x.Mi > 0 || x.Key == "free" {
			b.Parts = append(b.Parts, x)
		}
	}
	return b
}

// nodeFacts is what newCard reads besides the host row: the node as Kubernetes lists it, its pods read, the
// Leases it holds and its last action.
type nodeFacts struct {
	node, nodePods map[string]any
	holds          []string
	lastAction     *vm.VMActionRow
	// kubernetesKnown: the cluster answered, so a host it does not list is not one of its nodes.
	kubernetesKnown bool
}

func newCard(id, name string, cluster *string, h *vm.VMHostRow, f nodeFacts) Card {
	n, np := f.node, f.nodePods
	c := Card{ID: id, Name: name, Cluster: cluster, Roles: []string{}, Holds: f.holds, LastAction: f.lastAction, Flags: []Flag{}}
	if c.Holds == nil {
		c.Holds = []string{}
	}
	if n != nil {
		c.Roles = strs(n["roles"])
		c.ControlPlane = slicesContainsAny(c.Roles, "control-plane", "master")
		k := &K8s{Pressure: strs(n["pressure"]), Cordoned: n["unschedulable"] == true, Taints: strs(n["taints"])}
		if s, ok := n["status"].(string); ok {
			k.Ready = &s
		}
		c.K8s = k
	}
	usage := asMap(np["usage"])
	ws, wsOK := toMi(usage["podsWorkingSet"])
	alloc, allocOK := toMi(asMap(np["allocatable"])["memory"])
	if !allocOK {
		alloc, allocOK = toMi(asMap(n["allocatable"])["memory"])
	}
	if wsOK && allocOK {
		count, _ := num(np["podsTotal"])
		c.Pods = &Pods{Count: int(count), WorkingSetMi: ws, AllocatableMi: alloc, HeadroomMi: alloc - ws, Tone: headroomTone(alloc - ws)}
	}
	c.Host = hostHalf(h)
	if h != nil {
		units := h.Units
		if units == nil {
			units = []string{}
		}
		c.Agent = &Agent{Version: h.Version, LastSeenSeconds: h.LastSeenSeconds, Units: units}
	}
	if c.ControlPlane && c.Host != nil && c.Pods != nil {
		c.Budget = budgetOf(c.Host, c.Pods)
	}
	c.Flags = flagsOf(c, h, f)
	return c
}

func slicesContainsAny(have []string, want ...string) bool {
	for _, w := range want {
		if slices.Contains(have, w) {
			return true
		}
	}
	return false
}

// flagsOf lists what deserves a look, worst first (equal tones keep this order).
func flagsOf(c Card, h *vm.VMHostRow, f nodeFacts) []Flag {
	out := []Flag{}
	if k := c.K8s; k != nil {
		out = append(out, k8sFlags(k)...)
	}
	if p := c.Pods; p != nil && p.Tone != ToneOK {
		out = append(out, Flag{fmt.Sprintf("pods %dMi from allocatable", p.HeadroomMi), p.Tone})
	}
	if m := c.Host; m != nil {
		out = append(out, machineFlags(m)...)
	}
	if c.K8s != nil && c.K8s.Cordoned {
		out = append(out, Flag{"cordoned", ToneWarning})
	}
	if c.Cluster != nil && f.kubernetesKnown && f.node == nil {
		out = append(out, Flag{"not a node of this cluster", ToneWarning})
	}
	out = append(out, agentFlags(c, h)...)
	if a := f.lastAction; a != nil && (a.Status == "failed" || a.Status == "refused") {
		out = append(out, Flag{"last restart " + a.Status, ToneWarning})
	}
	slices.SortStableFunc(out, func(a, b Flag) int { return cmp.Compare(toneRank[a.Tone], toneRank[b.Tone]) })
	return out
}

func k8sFlags(k *K8s) (out []Flag) {
	if k.Ready == nil || *k.Ready != "True" {
		ready := "unknown"
		if k.Ready != nil {
			ready = *k.Ready
		}
		out = append(out, Flag{"Ready: " + ready, ToneCritical})
	}
	for _, p := range k.Pressure {
		out = append(out, Flag{p, ToneCritical})
	}
	return out
}

func machineFlags(m *Machine) (out []Flag) {
	if m.Disk != nil && m.Disk.Tone != ToneOK {
		out = append(out, Flag{fmt.Sprintf("root disk %d%%", m.Disk.UsedPct), m.Disk.Tone})
	}
	if m.AvailableMi < 200 {
		tone := ToneWarning
		if m.AvailableMi < 100 {
			tone = ToneCritical
		}
		out = append(out, Flag{fmt.Sprintf("%dMi available on the host", m.AvailableMi), tone})
	}
	return out
}

// agentFlags is what the host's devops-vm-agent says, or fails to say.
func agentFlags(c Card, h *vm.VMHostRow) []Flag {
	switch {
	case h == nil:
		return []Flag{{"no devops-vm-agent reports here", ToneWarning}}
	case h.Snapshot == nil:
		v := "?"
		if h.Version != nil {
			v = *h.Version
		}
		return []Flag{{fmt.Sprintf("agent v%s sends no snapshot", v), ToneWarning}}
	case c.Host != nil && c.Host.Stale:
		return []Flag{{fmt.Sprintf("snapshot %ds old", c.Host.AgeSeconds), ToneWarning}}
	}
	return nil
}
