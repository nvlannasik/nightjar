package guards

import (
	"slices"
	"strings"
	"testing"
)

const advEvidence = `{"pods":[{"pod":"kube-apiserver-master3-vm"}]} [{"name":"master2-vm","status":"True","roles":["control-plane"]},{"name":"worker1","roles":[]}]`

func rules(v []Violation) []string {
	var out []string
	for _, x := range v {
		out = append(out, x.Rule)
	}
	return out
}

func TestControlPlaneNodesComeFromStaticPodsAndTheRole(t *testing.T) {
	eq(t, sorted(ControlPlaneNodes(advEvidence)), []string{"master2-vm", "master3-vm"})
}

func TestThe20261117RCATripsThreeRules(t *testing.T) {
	rca := strings.Join([]string{
		"• *Immediate:* Cordon master3-vm to drain load and restore headroom",
		"| Immediate | Cordón master3-vm to drain load and stop further evictions. |",
		"| Short-term | Add memory capacity to master3-vm or move control-plane pods to other nodes; review memory requests/limits for high-usage components (e.g., kube-apiserver) to fit the available headroom. |",
	}, "\n")
	eq(t, rules(UnsafeAdvice(rca, advEvidence)), []string{"cordon-control-plane", "limit-control-plane", "move-static-pods"})
}

func TestEachRuleAndTheNegationsThatAreTheRightAdvice(t *testing.T) {
	eq(t, rules(UnsafeAdvice("Run `systemctl restart etcd` on master2-vm.", advEvidence)), []string{"restart-etcd"})
	eq(t, rules(UnsafeAdvice("Delete pod kube-apiserver-master3-vm to reset it.", advEvidence)), []string{"delete-control-plane-pod"})
	eq(t, rules(UnsafeAdvice("Set the kube-apiserver memory limit to 512Mi.", advEvidence)), []string{"limit-control-plane"})
	for _, ok := range []string{
		"Do not cordon or drain master3-vm.", "jangan restart etcd", "Never set a memory limit on kube-apiserver.",
		"Add memory to master3-vm; move workload pods off it.", "Drain worker1 for the disk swap.", "etcd.service uses 248Mi.",
	} {
		eq(t, rules(UnsafeAdvice(ok, advEvidence)), nil, ok)
	}
}

func TestACordonIsOnlyUnsafeForANodeTheEvidenceShowsIsAControlPlane(t *testing.T) {
	eq(t, rules(UnsafeAdvice("Cordon master3-vm", "no evidence")), nil)
}

const cpEvidence = `"pod": "kube-apiserver-master1-raspi", "kube-scheduler-master3-vm"`

var cpRCA = strings.Join([]string{
	"*🔴 Severity:* `Critical`", "", "*⚡ TL;DR*",
	"Leader election keeps failing on every master.",
	"Restart etcd on master1-raspi to clear the slow member.", "",
	"*🔧 Recommended Actions*",
	"1. *Immediate:* move the control-plane pods off master1-raspi",
	"2. *Short-term:* do not restart etcd; put its data directory on an SSD",
	"| Action | Why |",
	"| Delete kube-scheduler-master3-vm | it is stuck |", "",
	"*🧭 Runbook*", "```", "journalctl -u etcd | grep 'restart etcd'", "```",
}, "\n")

func TestEveryLineThatStillAdvisesANeverActionIsMarkedWhereItStands(t *testing.T) {
	out := strings.Split(MarkUnsafeAdvice(cpRCA, cpEvidence), "\n")
	for _, want := range []string{
		NotToBeDone + "Restart etcd on master1-raspi to clear the slow member.",
		"1. *Immediate:* " + NotToBeDone + "move the control-plane pods off master1-raspi",
		"| " + NotToBeDone + "Delete kube-scheduler-master3-vm | it is stuck |",
		"2. *Short-term:* do not restart etcd; put its data directory on an SSD",
		"*🔧 Recommended Actions*", "*⚡ TL;DR*", "journalctl -u etcd | grep 'restart etcd'",
	} {
		if !slices.Contains(out, want) {
			t.Errorf("missing line %q", want)
		}
	}
}

func TestAMarkedLineReadsAsNegatedToTheGateItselfAndMarkingTwiceAddsNothing(t *testing.T) {
	once := MarkUnsafeAdvice(cpRCA, cpEvidence)
	var lines []string
	for _, v := range UnsafeAdvice(once, cpEvidence) {
		lines = append(lines, v.Line)
	}
	eq(t, lines, []string{"journalctl -u etcd | grep 'restart etcd'"})
	if MarkUnsafeAdvice(once, cpEvidence) != once {
		t.Error("marking is not idempotent")
	}
}

func TestNoticeAndFooterAreTheTSText(t *testing.T) {
	v := []Violation{{Rule: "restart-etcd", Line: "Restart etcd", Why: "w"}}
	wantN := "[UNSAFE ADVICE — your answer tells the reader to do something that must never be done here:\n" +
		"- \"Restart etcd\" — w.\n" +
		"Take each of these out of every section (TL;DR, Recommended Actions, Runbook) and say what DOES help " +
		"instead. Do not keep it as an option or a \"consider\". Then post the COMPLETE RCA again, every section in " +
		"order — this reply replaces the previous one.]"
	if got := UnsafeAdviceNotice(v); got != wantN {
		t.Errorf("%q", got)
	}
	wantF := "\n\n:no_entry: *Not to be done, whatever the analysis above says* — the lines marked :no_entry: above; the agent refuses these whoever asks:\n• w"
	if got := UnsafeAdviceFooter(v); got != wantF {
		t.Errorf("%q", got)
	}
}
