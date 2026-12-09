package guards

import (
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/prompts"
)

// The playbook names every never-action, so a model that copies it word for word must not be held
// by the unsafe-advice gate for doing exactly what the playbook says (ports skills/control-plane.test.ts).
func TestThePlaybooksOwnWordsPassTheUnsafeAdviceGate(t *testing.T) {
	r, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	evidence := "kube-apiserver-master1-raspi kube-controller-manager-master2-vm kube-scheduler-master3-vm"
	found := false
	for _, s := range r.All() {
		if s.Name == "control-plane" {
			found = true
			eq(t, rules(UnsafeAdvice(s.Body, evidence)), nil)
		}
	}
	if !found {
		t.Fatal("no control-plane playbook")
	}
}
