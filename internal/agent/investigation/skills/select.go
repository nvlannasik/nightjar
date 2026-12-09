package skills

import (
	"sort"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Select picks the skills for one trigger: every always-skill, every mode-keyed skill that matches
// the tag, and the best MaxMatchedSkills of the rest by distinct matches (ties by name).
func (r *Registry) Select(trigger string) Selection { return r.SelectExcluding(trigger, nil) }

// SelectExcluding is Select without the skills already loaded for the thread.
func (r *Registry) SelectExcluding(trigger string, already map[string]struct{}) Selection {
	text := jsstr.Cut16(trigger, triggerMaxChars)
	modeTag := modeTagRE.FindString(text)

	type scored struct {
		skill *Skill
		hits  int
	}
	var selected []*Skill
	var cands []scored
	for _, s := range r.skills {
		if _, skip := already[s.Name]; skip {
			continue
		}
		if s.When == nil {
			selected = append(selected, s)
			continue
		}
		// Distinct substrings, not raw count: a word repeated 40 times is one signal, not forty.
		distinct := map[string]struct{}{}
		for _, m := range s.Matches(text) {
			distinct[strings.ToLower(m)] = struct{}{}
		}
		if len(distinct) == 0 {
			continue
		}
		// A skill keyed on the run MODE describes the shape of the answer, not the fault, so it
		// bypasses MaxMatchedSkills the way an always-skill does. Without this rca-format ties with
		// three one-hit playbooks and loses the name tiebreak: an alert answered in no format.
		if modeTag != "" && len(s.Matches(modeTag)) > 0 {
			selected = append(selected, s)
		} else {
			cands = append(cands, scored{s, len(distinct)})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].hits != cands[j].hits {
			return cands[i].hits > cands[j].hits
		}
		return cands[i].skill.Name < cands[j].skill.Name
	})
	sel := Selection{Selected: selected}
	for i, c := range cands {
		if i < MaxMatchedSkills {
			sel.Selected = append(sel.Selected, c.skill)
		} else {
			sel.Overflow = append(sel.Overflow, c.skill.Name)
		}
	}
	return sel
}
