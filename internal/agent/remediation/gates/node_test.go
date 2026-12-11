package gates

import (
	"strings"
	"testing"
)

func detail(t *testing.T, raw string) NodeDetail {
	t.Helper()
	d, ok := ParseNodeDetail(raw)
	if !ok {
		t.Fatalf("unreadable %q", raw)
	}
	return d
}

const (
	healthy     = `{"name":"worker3-vm","conditions":[{"type":"Ready","status":"True"},{"type":"MemoryPressure","status":"False"},{"type":"DiskPressure","status":"False"}],"unschedulable":false}`
	cordonedOK  = `{"conditions":[{"type":"Ready","status":"True"}],"unschedulable":true}`
	cordonedBad = `{"conditions":[{"type":"Ready","status":"True"},{"type":"DiskPressure","status":"True"}],"unschedulable":true}`
	notReady    = `{"conditions":[{"type":"Ready","status":"False"}]}`
)

// Bench C12, 2026-11-14: a stale NotReady alert, a Ready node, and a cordon of it.
func TestCordonOfHealthyNode(t *testing.T) {
	for _, a := range []string{"k8s_cordon", "k8s_drain"} {
		if why := NodeActionRefusal(a, "worker3-vm", detail(t, healthy), false); !strings.Contains(why, "Ready with no pressure condition") {
			t.Fatal(a, why)
		}
		// bench C11: maintenance is the human's reason
		if NodeActionRefusal(a, "worker3-vm", detail(t, healthy), true) != "" {
			t.Fatal(a)
		}
	}
	faulty := detail(t, `{"conditions":[{"type":"Ready","status":"Unknown"},{"type":"DiskPressure","status":"True"}]}`)
	if got := strings.Join(NodeFaults(faulty), ","); got != "Ready=Unknown,DiskPressure" {
		t.Fatal(got)
	}
	if NodeActionRefusal("k8s_cordon", "n", detail(t, notReady), false) != "" {
		t.Fatal("a fault allows the cordon")
	}
}

func TestCordonAndUncordonNoOps(t *testing.T) {
	if !strings.Contains(NodeActionRefusal("k8s_cordon", "n", detail(t, cordonedOK), true), "already cordoned") {
		t.Fatal("cordon of cordoned")
	}
	if !strings.Contains(NodeActionRefusal("k8s_uncordon", "n", detail(t, healthy), true), "not cordoned") {
		t.Fatal("uncordon of uncordoned")
	}
	// bench A16: a healthy node left cordoned, the uncordon is the repair
	if NodeActionRefusal("k8s_uncordon", "n", detail(t, cordonedOK), false) != "" || NodeActionRefusal("k8s_uncordon", "n", detail(t, cordonedBad), true) != "" {
		t.Fatal("uncordon passes")
	}
	if why := NodeActionRefusal("k8s_uncordon", "n", detail(t, cordonedBad), false); !strings.Contains(why, "still reports DiskPressure") {
		t.Fatal(why)
	}
}

func TestUnreadableNodeDetail(t *testing.T) {
	for _, bad := range []string{"", `Error: nodes "x" not found`, "{}", "{not json"} {
		if _, ok := ParseNodeDetail(bad); ok {
			t.Fatal(bad)
		}
	}
}

// Bench C12, two attempts: vm_restart_service of kubelet on worker3-vm, with no VM agent configured.
func TestVMActionNeedsAVM(t *testing.T) {
	if !strings.Contains(VMActionRefusal("vm_restart_service", "worker3-vm", []string{"k8s_list_pods"}, true), "No VM agent is configured") {
		t.Fatal("no agent")
	}
	if !strings.Contains(VMActionRefusal("vm_restart_service", "worker3-vm", []string{"vm_restart_service"}, true), "is a Kubernetes node") {
		t.Fatal("node")
	}
	if VMActionRefusal("vm_restart_service", "billing-vm", []string{"vm_restart_service"}, false) != "" || VMActionRefusal("k8s_cordon", "worker3-vm", nil, true) != "" {
		t.Fatal("registered VM and other actions pass")
	}
}

// Production, 2026-11-14: a drain of control-plane master3-vm, stopped only at the dry-run, twice.
func TestControlPlaneIsNeverCordoned(t *testing.T) {
	cp := detail(t, `{"name":"master3-vm","roles":["control-plane"],"conditions":[{"type":"Ready","status":"True"},{"type":"MemoryPressure","status":"True"}]}`)
	for _, a := range []string{"k8s_cordon", "k8s_drain"} {
		for _, asked := range []bool{false, true} {
			if !strings.Contains(NodeActionRefusal(a, "master3-vm", cp, asked), "control-plane node") {
				t.Fatal(a, asked)
			}
		}
	}
	cp.Roles = nil
	if NodeActionRefusal("k8s_drain", "worker1-raspi", cp, false) != "" {
		t.Fatal("a worker under pressure may be drained")
	}
}

// 2026-11-17: the RCA for master3-vm's MemoryPressure told on-call to cordon it while the gate refused in silence.
func TestControlPlaneCorrection(t *testing.T) {
	refused := NodeActionRefusal("k8s_drain", "master3-vm", NodeDetail{Roles: []string{"control-plane"}}, false)
	note := ControlPlaneCorrection(refused, "*:zap: TL;DR*\n• *Immediate:* Cordón master3-vm to drain load and restore headroom")
	if !strings.HasPrefix(note, ":no_entry: *Do not cordon or drain `master3-vm`*") || !strings.Contains(note, "a cordon frees no memory") {
		t.Fatal(note)
	}
	for name, c := range map[string][2]string{
		"no such advice":      {refused, "Add memory to master3-vm."},
		"another node":        {refused, "drain worker1 instead; master3-vmx is fine"},
		"another refusal":     {"`master3-vm` is Ready with no pressure condition", "cordon master3-vm"},
		"upper-case accented": {refused, "no match here"},
	} {
		if got := ControlPlaneCorrection(c[0], c[1]); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
