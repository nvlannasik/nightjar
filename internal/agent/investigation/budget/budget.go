// Package budget decides what fits in a request: the smallest backend's window, tool-result
// compaction at ingest, and the assembly of skills and history into one request. It is the TS
// agent's `context/` module (renamed, since `context` shadows the stdlib). Every length here is
// UTF-16 code units, as JS `.length`, so a decision matches the TS one on the same text.
package budget

import (
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/response"
)

const (
	// CharsPerToken is three, not the usual four: the context is dominated by JSON tool results,
	// which tokenize far worse than prose. Over-estimating wastes window; under-estimating is a 400
	// or a silent server-side truncation of evidence.
	CharsPerToken      = 3
	BudgetSafetyMargin = 1024
)

// DefaultContextTokens is a backend kind's window when none is declared.
var DefaultContextTokens = map[string]int{"claude": 200_000, "openai-compatible": 128_000, "private-llm": 32_000}

// Budget is the process-wide window and the room kept clear for the answer.
type Budget struct {
	ContextTokens, ReserveTokens int
	// Smallest and Loudest name the backends that set the two numbers; Validate quotes them.
	Smallest, Loudest string
	LoudestOutput     int
}

// EstimateTokens is Math.ceil(text.length / 3).
func EstimateTokens(text string) int { return (jsstr.Len16(text) + CharsPerToken - 1) / CharsPerToken }

// jsonUnits is JSON.stringify(v). Go escapes U+2028/9 where JS does not, so they are
// put back before measuring; HTML escaping is already off in response.Marshal.
func jsonUnits(v any) string {
	b, err := response.Marshal(v)
	if err != nil {
		return ""
	}
	return strings.NewReplacer(` `, " ", ` `, " ").Replace(string(b))
}

func blockText(b llm.ContentBlock) string {
	s := b.Text + b.Content + b.Name
	if b.Input != nil { // JS: `b.input ?` — an empty object is truthy, undefined is not
		s += jsonUnits(b.Input)
	}
	return s
}

// EstimateMessage counts a string body whole, a block body block by block (each rounded up).
func EstimateMessage(m llm.Message) int {
	if m.Content.Blocks == nil {
		return EstimateTokens(m.Content.Text)
	}
	n := 0
	for _, b := range m.Content.Blocks {
		n += EstimateTokens(blockText(b))
	}
	return n
}

func carriesBlock(m llm.Message, role, typ string) bool {
	return m.Role == role && slices.ContainsFunc(m.Content.Blocks, func(b llm.ContentBlock) bool { return b.Type == typ })
}

func carriesToolResult(m llm.Message) bool { return carriesBlock(m, "user", "tool_result") }
func carriesToolUse(m llm.Message) bool    { return carriesBlock(m, "assistant", "tool_use") }

// FitResult is what survives the budget.
type FitResult struct {
	History         []llm.Message
	Skills          []*skills.Skill
	SkillsDropped   []string
	MessagesDropped int
}

// An always-skill is a contract (rca-format makes the answer parseable downstream), so it is taken
// off the top rather than competing with the playbooks: the greedy fill drops the biggest first,
// and rca-format IS the biggest.
func splitAlways(all []*skills.Skill) (always, matched []*skills.Skill) {
	for _, s := range all {
		if s.When == nil {
			always = append(always, s)
		} else {
			matched = append(matched, s)
		}
	}
	return always, matched
}

// fitSkills is a greedy fill over what `used` leaves, smallest body first. Even an empty history
// goes through it: handing back an unmeasured skill list overflows the window on the path that
// looks too trivial to check.
func fitSkills(in []*skills.Skill, used, available int) (kept []*skills.Skill, dropped []string) {
	sorted := slices.Clone(in)
	slices.SortStableFunc(sorted, func(a, b *skills.Skill) int { return jsstr.Len16(a.Body) - jsstr.Len16(b.Body) })
	for _, s := range sorted {
		if t := EstimateTokens(s.Body); used+t <= available {
			used += t
			kept = append(kept, s)
		} else {
			dropped = append(dropped, s.Name)
		}
	}
	return kept, dropped
}

// FitToBudget fits skills and history into `available` tokens. Pinned, whatever the budget says:
// the opening message, the latest, and (when the latest carries tool_results) the assistant
// message holding the matching tool_use. What the pins leave goes to the history's middle first,
// newest first, and only then to the skills: history is evidence, a skill is advice. The window
// is advanced past any leading orphaned tool_result.
func FitToBudget(history []llm.Message, all []*skills.Skill, available int) FitResult {
	always, matched := splitAlways(all)
	reserved := 0
	for _, s := range always {
		reserved += EstimateTokens(s.Body)
	}
	if len(history) == 0 {
		kept, dropped := fitSkills(matched, reserved, available)
		return FitResult{History: []llm.Message{}, Skills: append(always, kept...), SkillsDropped: dropped}
	}

	last := len(history) - 1
	pinFrom := last
	if last > 0 && carriesToolResult(history[last]) && carriesToolUse(history[last-1]) {
		pinFrom = last - 1
	}
	pinFrom = max(pinFrom, 1) // index 0 is the first message, pinned on its own
	used := reserved + EstimateMessage(history[0])
	for i := pinFrom; i <= last; i++ {
		used += EstimateMessage(history[i])
	}

	// History before skills, against the same counter: reversed, a skill that happens to fit
	// consumes budget a message needed.
	mid := pinFrom - 1
	for ; mid > 0; mid-- {
		t := EstimateMessage(history[mid])
		if used+t > available {
			break
		}
		used += t
	}
	kept, skillsDropped := fitSkills(matched, used, available)

	out := append([]llm.Message{history[0]}, history[mid+1:]...)
	start := 1 // the window must open on a clean turn boundary
	for start < len(out)-1 && carriesToolResult(out[start]) {
		start++
	}
	if start > 1 {
		out = append([]llm.Message{out[0]}, out[start:]...)
	}
	return FitResult{History: out, Skills: append(always, kept...), SkillsDropped: skillsDropped, MessagesDropped: len(history) - len(out)}
}
