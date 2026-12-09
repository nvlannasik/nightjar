// Package loop holds the investigation loop's control surface: the ceilings and the notices they
// inject, the gates' pure decisions, the tool memo key (also the replay harness's tool-match key),
// the evidence stamps, the run's options and mutable state, and the log-gap rule. Ported from
// agent/loop/{control,run-state,log-gap}.ts; the runner that drives them is Tasks 7-9's.
package loop

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

const (
	// MaxIterations is the LLM calls one run may spend.
	MaxIterations = 10
	// MaxLogFanout is, in conversation mode, the most distinct pods whose logs may be fetched in one
	// round: a generic name matching many pods should produce a "which one?" question, not a dump.
	MaxLogFanout = 2
	// NoToolBudget is maxToolRounds = Infinity: the alert path and an explicit investigation pass none.
	NoToolBudget = math.MaxInt
)

// RunMode is what kind of run this is. It is passed in and never inferred: `rca-format` loads only
// outside conversation, the log-gap gate fires only on alert, and a delegate is an alert because it
// is a slice of one.
type RunMode string

// The three run modes.
const (
	ModeAlert         RunMode = "alert"
	ModeInvestigation RunMode = "investigation"
	ModeConversation  RunMode = "conversation"
)

// RunModes lists every mode, in TS order.
var RunModes = []RunMode{ModeAlert, ModeInvestigation, ModeConversation}

// ModeTag is the tag runInvestigation puts at the head of the skill trigger.
func ModeTag(m RunMode) string { return skills.ModeTag(string(m)) }

// KeysOnMode reports a skill that describes the shape of the answer, not the fault.
func KeysOnMode(s *skills.Skill) bool { return s.KeysOnMode() }

// ForcedState is what ForcedFinalAnswer reads.
type ForcedState struct {
	ToolRounds    int
	MaxToolRounds int // NoToolBudget when the run has none
	Iterations    int
	MaxIterations int
	// Depth is 0 for the lead investigation, 1 for a delegate.
	Depth int
	// OutOfTime is the wall-clock deadline having passed: the third ceiling.
	OutOfTime bool
}

// ForcedFinalAnswer is the notice to inject so the run ends in one more tool-free LLM call, or ""
// to keep going. The depth check comes before all three ceilings: a delegate's reader is the lead
// investigation. For the lead the tool budget wins (conversation mode's format rule lives on it),
// then the iteration ceiling, which fires at maxIterations-1 so a turn is always left to answer in,
// and last the clock: a run that trips a countable ceiling on the same turn is told that reason.
func ForcedFinalAnswer(s ForcedState) string {
	toolBudget := s.ToolRounds >= s.MaxToolRounds
	iterCeiling := s.Iterations >= s.MaxIterations-1
	if s.Depth > 0 {
		if toolBudget || iterCeiling || s.OutOfTime {
			return DelegateBudgetNotice
		}
		return ""
	}
	switch {
	case toolBudget:
		return ToolBudgetNotice
	case iterCeiling:
		return IterationCeilingNotice
	case s.OutOfTime:
		return TimeBudgetNotice
	}
	return ""
}

// NoToolRoundLeft reports whether a gate that asks for a FETCH must stand down: such a nudge costs
// two calls, the fetch then the answer, and spending the answer turn on the fetch ends the loop in
// the apology, discarding the answer the gate was holding.
func NoToolRoundLeft(toolsDisabled bool, iterations, maxIterations int) bool {
	return toolsDisabled || iterations >= maxIterations-1
}

var scopeDeclineRE = regexp.MustCompile(`outside what i do|di luar (?:yang saya|lingkup|cakupan|tugas|scope)`)

// asciiLower lowers A-Z only, as a JS /i without the u flag folds: strings.ToLower would also turn
// U+212A (Kelvin) into k.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}, s)
}

// DeclinesAlert: an alert answered with the out-of-scope line. An alert cannot be out of scope —
// Alertmanager sent it — so the mode decides, and the length (under 600 UTF-16 units) keeps an RCA
// that merely QUOTES the line out.
func DeclinesAlert(mode RunMode, answer string) bool {
	return mode == ModeAlert && jsstr.Len16(answer) < 600 && scopeDeclineRE.MatchString(asciiLower(answer))
}

// AlertDeclinedFallback replaces an alert answered with the decline twice.
func AlertDeclinedFallback(toolRounds int) string {
	return fmt.Sprintf("⚠️ The model answered this alert with its out-of-scope line, twice. That is a model failure, not "+
		"a finding — an alert is always in scope. The investigation ran %d tool round(s) and "+
		"produced no RCA; re-run it from this thread.", toolRounds)
}

// fabricatedFenceRE is the group that follows a fence: a timestamp, a JSON level/msg field, a logfmt
// level or a pod-failure word. Lowercase: the haystack is asciiLower'd.
var fabricatedFenceRE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}t\d{2}:\d{2}|"level"` + sp + `*:|"msg"` + sp + `*:|\blevel=(?:error|warn|info)\b|\b(?:crashloopbackoff|oomkilled|imagepullbackoff)\b`)

const sp = "[" + jsstr.SpaceClass + "]"

// fenceWindow is TS's `[\s\S]{0,4000}?` between the fence and the evidence.
const fenceWindow = 4000

// fencedEvidence is /```[\s\S]{0,4000}?(evidence)/i. Go's regexp caps a repeat at 1000, so each fence
// is found by hand and the window measured in UTF-16 units.
func fencedEvidence(answer string) bool {
	low := asciiLower(answer)
	for from := 0; ; {
		i := strings.Index(low[from:], "```")
		if i < 0 {
			return false
		}
		rest := low[from+i+3:]
		if m := fabricatedFenceRE.FindStringIndex(rest); m != nil && jsstr.Len16(rest[:m[0]]) <= fenceWindow {
			return true
		}
		from += i + 1
	}
}

// FabricatesEvidence: the answer presents tool output it never fetched — a fenced block holding log
// or cluster output, or (with zero tool calls behind it) any resource name it cites, which by
// definition came from no tool result. CitedNames is the extractor the grounding warning uses.
func FabricatesEvidence(answer string) bool {
	return fencedEvidence(answer) || len(guards.CitedNames(answer)) > 0
}

// NeedsEvidenceState is what NeedsEvidence reads.
type NeedsEvidenceState struct {
	Mode          RunMode
	ToolRounds    int
	Nudged        bool
	ToolsDisabled bool
	// Answer is the answer just written, for the fabrication branch. Empty = the alert-mode rule only.
	Answer string
}

// NeedsEvidence: send an answer back to look. Alert mode with zero tool rounds, or any mode whose
// tool-free answer fabricates evidence; spent once, and never with tools already off.
func NeedsEvidence(s NeedsEvidenceState) bool {
	if s.Nudged || s.ToolsDisabled || s.ToolRounds > 0 {
		return false
	}
	return s.Mode == ModeAlert || FabricatesEvidence(s.Answer)
}
