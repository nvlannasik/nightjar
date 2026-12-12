package replay

import (
	"regexp"
	"slices"
)

// Verdict is a replay scored against its case.
type Verdict struct {
	Outcome string // passed | failed | diverged | crashed
	Why     []string
}

// Score scores r against e (spec §8.1). Answer patterns are case-insensitive regexes, gates
// `name:outcome`; a divergence passes only when the case allows it.
func Score(r Result, e Expect) Verdict {
	var v Verdict
	switch r.Outcome {
	case OutcomeCrashed:
		v.Outcome, v.Why = OutcomeCrashed, []string{r.Where}
		return v
	case OutcomeDiverged:
		if e.AllowDiverge {
			v.Outcome = OutcomePassed
		} else {
			v.Outcome, v.Why = OutcomeDiverged, []string{r.Where}
		}
		return v
	}
	if e.Answer != nil {
		v.Why = append(v.Why, answerMisses(r.Answer, *e.Answer)...)
	}
	if e.Gates != nil {
		v.Why = append(v.Why, gateMisses(r.Gates, *e.Gates)...)
	}
	if e.Proposal != nil {
		got, want := "none", "none"
		if r.Proposal != nil && r.Proposal.Action != "" {
			got = r.Proposal.Action
		}
		if e.Proposal.Action != nil {
			want = *e.Proposal.Action
		}
		if got != want {
			v.Why = append(v.Why, "proposal "+got+", expected "+want)
		}
	}
	v.Outcome = OutcomePassed
	if len(v.Why) > 0 {
		v.Outcome = OutcomeFailed
	}
	return v
}

func answerMisses(answer string, p Patterns) []string {
	var why []string
	match := func(pat string) (bool, bool) {
		re, err := regexp.Compile("(?i)" + pat)
		if err != nil {
			why = append(why, "bad pattern /"+pat+"/: "+err.Error())
			return false, false
		}
		return re.MatchString(answer), true
	}
	for _, pat := range p.Must {
		if ok, valid := match(pat); valid && !ok {
			why = append(why, "answer lacks /"+pat+"/")
		}
	}
	for _, pat := range p.MustNot {
		if ok, valid := match(pat); valid && ok {
			why = append(why, "answer has /"+pat+"/")
		}
	}
	return why
}

func gateMisses(got []string, p Patterns) []string {
	var why []string
	for _, g := range p.Must {
		if !slices.Contains(got, g) {
			why = append(why, "gate "+g+" did not fire")
		}
	}
	for _, g := range p.MustNot {
		if slices.Contains(got, g) {
			why = append(why, "gate "+g+" fired")
		}
	}
	return why
}
