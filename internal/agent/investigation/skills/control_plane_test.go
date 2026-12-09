package skills_test

import (
	"slices"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
)

func TestControlPlaneGroupSelectsItFirst(t *testing.T) {
	g := loadGolden(t)
	sel := shipped(t).Select("[mode:alert] " + g.ControlPlane.Group).Selected
	var playbooks []string
	for _, s := range sel {
		if s.Name != "rca-format" {
			playbooks = append(playbooks, s.Name)
		}
	}
	if len(playbooks) > skills.MaxMatchedSkills || playbooks[0] != "control-plane" {
		t.Fatal(playbooks)
	}
}

func TestOneStaticPodIsEnoughAndAnOrdinaryCrashLoopIsLeftAlone(t *testing.T) {
	g, r := loadGolden(t), shipped(t)
	if !slices.Contains(nameList(r.Select("[mode:alert] "+g.ControlPlane.One).Selected), "control-plane") {
		t.Error("one static pod did not select control-plane")
	}
	if slices.Contains(nameList(r.Select("[mode:alert] "+g.ControlPlane.App).Selected), "control-plane") {
		t.Error("an ordinary crash loop selected control-plane")
	}
}

// Bench 2026-11-30: `control.?plane` matched every node listing and `etcd` every host snapshot.
func TestToolEvidenceSelectsItOnlyWhenAComponentIsFailing(t *testing.T) {
	r := shipped(t)
	picks := func(text string) bool { return slices.Contains(nameList(r.Select(text).Selected), "control-plane") }
	nodes := `[{"name":"master1-raspi","status":"True","roles":["control-plane"],"taints":["node-role.kubernetes.io/control-plane:NoSchedule"]},{"name":"worker1-raspi","status":"True","roles":[]}]`
	pods := `{"pods":[{"name":"kube-scheduler-master3-vm","namespace":"kube-system","status":"Running","ready":true,"restarts":424},{"name":"kube-vip-master2-vm","namespace":"kube-system","status":"Running","ready":true,"restarts":466}]}`
	snapshot := `{"processes":[{"name":"etcd","where":"etcd.service","rss":"212Mi"}],"services":[{"unit":"etcd.service","memory":"230Mi"}]}`
	for label, text := range map[string]string{"node listing": nodes, "kube-system pod listing": pods, "host snapshot": snapshot} {
		if picks(text) {
			t.Errorf("%s selected control-plane", label)
		}
	}
	for _, text := range []string{
		"Warning BackOff: Back-off restarting failed container kube-scheduler in pod kube-scheduler-master3-vm_kube-system",
		`{"name":"kube-vip-master2-vm","status":"CrashLoopBackOff","ready":false}`,
		"E1130 04:12:07 leaderelection.go:430] error retrieving resource lock: context deadline exceeded\nleaderelection lost",
	} {
		if !picks(text) {
			t.Errorf("not selected: %s", text)
		}
	}
}
