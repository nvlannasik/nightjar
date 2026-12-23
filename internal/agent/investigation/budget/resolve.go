package budget

import (
	"fmt"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
)

// WindowOf is a backend's context window: declared, else its kind's default, else the smallest
// default. An unrecognised provider gets the conservative window rather than a 200k assumption
// that fails at request time.
func WindowOf(s llm.Spec) int {
	if s.ContextTokens > 0 {
		return s.ContextTokens
	}
	if d, ok := DefaultContextTokens[s.Kind]; ok {
		return d
	}
	return DefaultContextTokens[llm.KindPrivate]
}

// OutputOf is the output ceiling a backend may emit: its own when declared, else the global.
// A private-llm worker holds its own LLM_MAX_TOKENS, so the spec value is a declaration of that
// setting, and the only way this process can know how much window to keep clear.
func OutputOf(s llm.Spec, fallback int) int {
	if s.MaxTokens > 0 {
		return s.MaxTokens
	}
	return fallback
}

// ResolveBudget is one budget for the whole process. The router picks a backend AFTER the request
// is built, so the request must survive whichever one it lands in, and the two halves are
// conservative in OPPOSITE directions: the window is the SMALLEST (the request must fit inside
// it), the reserve the LARGEST output ceiling (the answer must fit in what is left). Taking both
// from one backend answered 14.5k output tokens into a window not kept clear for them, with no
// error. With no registry the single provider's kind decides (pass the registry whenever the
// provider is "router": "router" is no kind and would collapse to the 32k floor).
func ResolveBudget(reg *llm.Registry, singleKind string, fallbackMax int) Budget {
	specs := []llm.Spec{{Name: singleKind, Kind: singleKind}}
	if reg != nil && len(reg.Backends) > 0 {
		specs = reg.Backends
	}
	smallest, loudest := specs[0], specs[0]
	for _, s := range specs {
		if WindowOf(s) < WindowOf(smallest) {
			smallest = s
		}
		if OutputOf(s, fallbackMax) > OutputOf(loudest, fallbackMax) {
			loudest = s
		}
	}
	out := OutputOf(loudest, fallbackMax)
	return Budget{ContextTokens: WindowOf(smallest), ReserveTokens: out + BudgetSafetyMargin, Smallest: smallest.Name, Loudest: loudest.Name, LoudestOutput: out}
}

// Available is what is left of the window for conversation once the reserve and the overhead are paid. Validate
// checks it at boot with the overhead of the tools the MCP server listed; every request is fitted to it with the
// overhead of the tools that run is offered; the dashboard reports it for the tools a local investigation is offered.
func (b Budget) Available(overheadTokens int) int {
	return b.ContextTokens - b.ReserveTokens - overheadTokens
}

// Validate refuses a window that cannot hold the system prompt, the tool schemas and the reserve:
// a misconfiguration should surface at deploy time, not during an incident. overheadTokens is
// measured by the caller, who knows which tools the MCP server returned.
func (b Budget) Validate(overheadTokens int) error {
	if b.Available(overheadTokens) > 0 {
		return nil
	}
	return fmt.Errorf(`LLM backend "%s" has a %d-token window, which leaves no room for conversation: `+
		`reserve %d (backend "%s" may emit %d output tokens) + system prompt and tools %d already exceed it. `+
		`Raise LLM_BACKEND_*_CONTEXT_TOKENS, lower LLM_BACKEND_*_MAX_TOKENS or MAX_TOKENS, or shorten prompts/system.md.`,
		b.Smallest, b.ContextTokens, b.ReserveTokens, b.Loudest, b.LoudestOutput, overheadTokens)
}
