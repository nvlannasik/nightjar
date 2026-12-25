package intake

import (
	"strings"
	"testing"
)

// What the model said before its report is neither posted nor stored; the trace says how much went, never what.
func TestTalkBeforeTheReportIsNeitherPostedNorStored(t *testing.T) {
	rca := answerOf(t, "alert-error-rate-proposal")
	g := newRig(newWorld(t))
	g.run.answer = "Understood, I will write the analysis now.\n[OUTPUT START]\n" + rca
	g.start(plainJob())
	if len(g.inc.stored) != 1 || g.inc.stored[0].RCA != rca {
		t.Fatalf("stored %q, want the report alone", g.inc.stored[0].RCA)
	}
	for _, p := range g.w.texts() {
		if strings.Contains(p, "I will write") || strings.Contains(p, "OUTPUT START") {
			t.Errorf("posted %q", p)
		}
	}
	var cuts []gateCall
	for _, c := range g.gates.calls {
		if c.Name == "rca-preface" {
			cuts = append(cuts, c)
		}
	}
	if len(cuts) != 1 || cuts[0].Outcome != "cut" || strings.Contains(cuts[0].Detail, "OUTPUT") || !strings.Contains(cuts[0].Detail, "58 characters") {
		t.Errorf("gate calls %+v", cuts)
	}

	again := newRig(newWorld(t))
	again.run.answer = rca
	again.start(plainJob())
	for _, c := range again.gates.calls {
		if c.Name == "rca-preface" {
			t.Errorf("nothing was cut, yet %+v", c)
		}
	}
}
