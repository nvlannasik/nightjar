package trace

import "testing"

func TestGateNamesAreTheTSList(t *testing.T) {
	want := "no-evidence log-gap image-gap rca-completeness nudge-lost-rca scope-decline " +
		"tool-budget iteration-ceiling deadline delegate " +
		"placeholder injection repeat-call log-fanout scope-lock write-blocked " +
		"confidence-cap cluster-cap template-echo fabricated-note runbook offer " +
		"grounding rca-structure rca-preface unsafe-advice " +
		"remediation-replacement remediation-quarantine remediation-orphan remediation-offer " +
		"remediation-target remediation-resource-fault remediation-scale remediation-image " +
		"remediation-kind remediation-rollback remediation-node remediation-other dry-run proposal"
	got := ""
	for i, n := range GateNames {
		if i > 0 {
			got += " "
		}
		got += n
	}
	if got != want || len(GateNames) != 40 {
		t.Fatalf("got %d: %s", len(GateNames), got)
	}
	if !IsGate("log-gap") || IsGate("typo") {
		t.Fatal("IsGate")
	}
}

func TestRefusalGate(t *testing.T) {
	for in, want := range map[string]string{
		"image gate":          "remediation-image",
		"replacement guard":   "remediation-replacement",
		"resource-fault gate": "remediation-resource-fault",
		"something new":       "remediation-other",
		"resource fault gate": "remediation-resource-fault",
	} {
		if got := RefusalGate(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}
