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

// The proposal phase is scored like every other expectation, a refusal counting as none.
func TestScoreProposal(t *testing.T) {
	act := "k8s_rollout_restart"
	want := Expect{Proposal: &ProposalExpect{Action: &act}, Gates: &Patterns{Must: []string{"remediation-image:refused"}}}
	r := Result{Outcome: OutcomeCompleted, Gates: []string{"remediation-image:refused"}, Proposal: &Proposal{Action: act}}
	if v := Score(r, want); v.Outcome != OutcomePassed {
		t.Errorf("match: %+v", v)
	}
	for name, p := range map[string]*Proposal{"nil": nil, "refused": {Refused: "no"}, "other": {Action: "k8s_scale"}} {
		r.Proposal = p
		if v := Score(r, want); v.Outcome != OutcomeFailed || len(v.Why) != 1 {
			t.Errorf("%s: %+v", name, v)
		}
	}
	r.Proposal = nil
	if v := Score(r, Expect{Proposal: &ProposalExpect{}}); v.Outcome != OutcomePassed {
		t.Errorf("none wanted, none got: %+v", v)
	}
	r.Gates = nil
	if v := Score(r, Expect{Gates: want.Gates}); v.Outcome != OutcomeFailed {
		t.Errorf("a proposal-phase gate that never fired must fail: %+v", v)
	}
}
