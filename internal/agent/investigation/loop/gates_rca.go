package loop

import (
	"fmt"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// UngroundedNotice: an RCA that names resources no tool result contained is held for one round. The
// notice gives both ways out — look it up, or take it out — so a successful round may run tools or
// none; that is why the gate has its own hold slot (GroundingHeld) rather than HeldBy.
func UngroundedNotice(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "`" + n + "`"
	}
	it := "them"
	if len(names) == 1 {
		it = "it"
	}
	return "[UNGROUNDED NAMES — your answer names " + strings.Join(quoted, ", ") + " in backticks, and no tool " +
		"result in this investigation, nor the alert, nor the change timeline contains " + it + ". A name in " +
		"backticks is read as a real object in this cluster: it reaches the on-call, the incident record and " +
		"the next investigation's recall. For each one, either call the tool that would show it and keep it " +
		"only if it comes back, or take it out. An EXAMPLE of something to create — a Role, a Secret, a " +
		"hostname — is not a resource: describe it in words (\"a Role granting `list` on pods\"), never as a " +
		"name. Do not put another name you have not seen in its place. Then post the COMPLETE RCA again, " +
		"every section in order — this reply replaces the previous one, so do not shorten what you wrote.]"
}

// groundedAnswer holds an RCA naming resources no tool result contained for one round. Only for a run
// whose caller handed over Opts.Grounding (the alert path): the evidence must be the same text the
// after-the-fact warning uses. The retry is taken only when it is still an RCA, lost no section and
// names FEWER ungrounded resources; anything else returns the RCA it interrupted. ok=false: nudged.
func (g *gateEnv) groundedAnswer(answer string) (string, bool, error) {
	s, rc := g.s, g.rc
	if rc.Opts.Grounding == "" {
		return answer, true, nil
	}
	// The same "given" as the after-the-fact check: the caller's evidence plus the playbook names.
	given := strings.Join(append([]string{rc.Opts.Grounding}, g.h.SkillNames()...), "\n")
	gapsOf := func(text string) ([]string, error) {
		hist, err := g.h.History(g.ctx, rc.ThreadID)
		return guards.GroundingGaps(text, hist, given), err
	}
	log := logger.FromContext(g.ctx)
	if s.GroundingHeld != nil {
		held := *s.GroundingHeld
		s.GroundingHeld = nil
		before, err := gapsOf(held)
		if err != nil {
			return "", false, err
		}
		after, err := gapsOf(answer)
		if err != nil {
			return "", false, err
		}
		isRca := rcatext.IsRCAResponse(answer)
		if isRca && len(guards.RcaGaps(answer)) <= len(guards.RcaGaps(held)) && len(after) < len(before) {
			log.Info(fmt.Sprintf("the grounding round left %d of %d ungrounded name(s)", len(after), len(before)))
			return answer, true, nil
		}
		still := "no longer an RCA"
		if isRca {
			still = "still an RCA"
		}
		log.Warn(fmt.Sprintf("the grounding round did not improve the RCA (%d → %d ungrounded, %s) — keeping the earlier answer", len(before), len(after), still))
		g.resolve(trace.NudgeKeptEarlier)
		return held, true, nil
	}
	// Two calls must be left — the look-up and the answer — or the retry can end in the apology.
	if s.GroundingNudged || NoToolRoundLeft(s.ToolsDisabled, s.Iterations, rc.MaxIterations) || !g.alive() || !rcatext.IsRCAResponse(answer) {
		return answer, true, nil
	}
	gaps, err := gapsOf(answer)
	if err != nil || len(gaps) == 0 {
		return answer, err == nil, err
	}
	s.GroundingNudged = true
	s.GroundingHeld = &answer
	log.Info(fmt.Sprintf("RCA names %d resource(s) no tool result contained (%s) — one more round", len(gaps), strings.Join(gaps, ", ")))
	g.gate("grounding", "nudge", strings.Join(gaps, ", "))
	return "", false, g.notice(UngroundedNotice(gaps))
}

// adviceChecked keeps advice that must never be done here (cordon a control plane, restart etcd…) out
// of the text a person acts on by hand. An RCA gets ONE rewrite round; the retry is taken only when it
// is still an RCA, lost no section and advises fewer. Whatever advice is left goes out with each line
// marked and a footer naming why it must not be done.
func (g *gateEnv) adviceChecked(answer string) (string, bool, error) {
	s, rc := g.s, g.rc
	hist, err := g.h.History(g.ctx, rc.ThreadID)
	if err != nil {
		return "", false, err
	}
	evidence := guards.ObservedText(hist, "") + "\n" + rc.Opts.Grounding
	log := logger.FromContext(g.ctx)
	if s.AdviceHeld != nil {
		held := *s.AdviceHeld
		s.AdviceHeld, s.AdviceFallback = nil, nil
		before, after := guards.UnsafeAdvice(held, evidence), guards.UnsafeAdvice(answer, evidence)
		take := rcatext.IsRCAResponse(answer) && len(guards.RcaGaps(answer)) <= len(guards.RcaGaps(held)) && len(after) < len(before)
		chosen, left, verb := held, before, "keeping the earlier RCA"
		if take {
			chosen, left, verb = answer, after, "taking the rewrite"
		} else {
			g.resolve(trace.NudgeKeptEarlier)
		}
		log.Info(fmt.Sprintf("the unsafe-advice round left %d of %d — %s", len(after), len(before), verb))
		if len(left) > 0 {
			chosen = guards.MarkUnsafeAdvice(chosen, evidence) + guards.UnsafeAdviceFooter(left)
		}
		return chosen, true, nil
	}
	found := guards.UnsafeAdvice(answer, evidence)
	if len(found) == 0 {
		return answer, true, nil
	}
	rules := make([]string, len(found))
	for i, f := range found {
		rules[i] = f.Rule
	}
	joined := strings.Join(rules, ", ")
	if !s.AdviceNudged && rcatext.IsRCAResponse(answer) && g.hasRoom() && g.alive() {
		s.AdviceNudged = true
		s.AdviceHeld = &answer
		fallback := guards.MarkUnsafeAdvice(answer, evidence) + guards.UnsafeAdviceFooter(found)
		s.AdviceFallback = &fallback
		log.Info(fmt.Sprintf("the answer advises never-actions (%s) — one rewrite round", joined))
		g.gate("unsafe-advice", "nudge", joined)
		return "", false, g.notice(guards.UnsafeAdviceNotice(found))
	}
	log.Warn(fmt.Sprintf("the answer advises never-actions (%s) and no round is left — posting it with the footer", joined))
	g.gate("unsafe-advice", "footer", joined)
	return guards.MarkUnsafeAdvice(answer, evidence) + guards.UnsafeAdviceFooter(found), true, nil
}
