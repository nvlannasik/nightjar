package replay

import "testing"

func TestScore(t *testing.T) {
	r := Result{Outcome: OutcomeCompleted, Answer: "Root Cause: missing env", Gates: []string{"log-gap:nudge"}}
	ok := Score(r, Expect{Answer: &Patterns{Must: []string{"root cause"}, MustNot: []string{"as requested"}},
		Gates: &Patterns{Must: []string{"log-gap:nudge"}}})
	if ok.Outcome != OutcomePassed {
		t.Errorf("passing case: %+v", ok)
	}
	bad := Score(r, Expect{Answer: &Patterns{Must: []string{"oomkilled"}}, Gates: &Patterns{MustNot: []string{"log-gap:nudge"}}})
	if bad.Outcome != OutcomeFailed || len(bad.Why) != 2 {
		t.Errorf("failing case: %+v", bad)
	}
	div := Result{Outcome: OutcomeDiverged, Where: "x"}
	if v := Score(div, Expect{}); v.Outcome != OutcomeDiverged || v.Why[0] != "x" {
		t.Errorf("divergence: %+v", v)
	}
	if v := Score(div, Expect{AllowDiverge: true}); v.Outcome != OutcomePassed {
		t.Errorf("allowed divergence: %+v", v)
	}
	if v := Score(Result{Outcome: OutcomeCrashed, Where: "boom"}, Expect{}); v.Outcome != OutcomeCrashed {
		t.Errorf("crash: %+v", v)
	}
}

// The proposal phase is 3e's: its expectations are reported as pending and never fail a 3c replay,
// while every other expectation in the same case still counts.
func TestScoreProposalPhaseIsPending3e(t *testing.T) {
	act := "k8s_rollout_restart"
	r := Result{Outcome: OutcomeCompleted, Gates: []string{"log-gap:nudge"}}
	v := Score(r, Expect{Proposal: &ProposalExpect{Action: &act},
		Gates: &Patterns{Must: []string{"log-gap:nudge", "remediation-image:refused", "dry-run:failed"}, MustNot: []string{"proposal:none"}}})
	if v.Outcome != OutcomePassed || len(v.Pending) != 4 {
		t.Errorf("pending: %+v", v)
	}
	if v := Score(r, Expect{Gates: &Patterns{Must: []string{"remediation-scale:refused", "offer:stripped"}}}); v.Outcome != OutcomeFailed ||
		len(v.Why) != 1 || v.Why[0] != "gate offer:stripped did not fire" {
		t.Errorf("a 3c gate still fails beside a pending one: %+v", v)
	}
}
