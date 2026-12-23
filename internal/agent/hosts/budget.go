package hosts

import "strings"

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

// k3sLabel names what one k3s.service holds: on k3s there are no control-plane pods and no etcd or kubelet
// units of their own, and this one process is their memory.
const k3sLabel = "k3s (API server, scheduler, controllers, kubelet and datastore in one process)"

// budgetOf splits the machine's memory from the pods up: the control plane's own pods, the rest of the pods,
// etcd, the runtime, the OS and what is left. Each part is clamped at zero: the two halves are read a few
// seconds apart from different counters, so the arithmetic can come out a little negative.
func budgetOf(h *Machine, p *Pods) *Budget {
	apiserver, controller, etcd := h.podProcs("kube-apiserver"), h.podProcs("kube-controller"), h.etcd()
	runtime := h.service("containerd.service") + h.service("kubelet.service")
	k3s := h.service("k3s.service")
	used := max(0, h.TotalMi-h.AvailableMi)
	all := []BudgetPart{
		{"apiserver", "kube-apiserver", apiserver}, {"controller", "controller-manager", controller},
		{"pods", "other pods", max(0, p.WorkingSetMi-apiserver-controller)}, {"etcd", "etcd (systemd)", etcd},
		{"k3s", k3sLabel, k3s}, {"runtime", "containerd + kubelet", runtime},
		{"os", "OS & other", max(0, used-p.WorkingSetMi-etcd-k3s-runtime)},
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
