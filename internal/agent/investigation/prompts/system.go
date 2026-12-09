// Package prompts builds the strings the agent loop sends as-is: the static system prompt, the time
// context and the mention marker. Their text is shared verbatim with the TypeScript agent.
package prompts

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	shipped "github.com/nvlannasik/nightjar/prompts"
)

// DelegationSection is appended to the core prompt only when delegation is enabled. It keys on the
// tool list, not the flag, so one cached string per process still holds.
const DelegationSection = "\n\n## Parallel Investigation\n\n" +
	"`delegate_investigation` hands ONE hypothesis to a delegate that investigates it in its own\n" +
	"context and reports back. It is not offered on every turn — when it is not in your tool list,\n" +
	"investigate everything yourself and do not mention it.\n\n" +
	"Use it when the incident has two or more genuinely different candidate causes that each need\n" +
	"their own multi-step investigation: a deploy regression, resource exhaustion, a failing\n" +
	"dependency. Issue them in the SAME turn so they run in parallel; a later turn cannot delegate\n" +
	"again. Investigating competing causes in one context is what makes the evidence for one bleed\n" +
	"into the reasoning about another — that is the problem this solves.\n\n" +
	"Do NOT delegate to fetch one piece of data. Call the data tool directly; a delegate costs a\n" +
	"whole investigation to answer what one call answers.\n\n" +
	"A delegate reports prose, and its claims name the tool that produced them. A claim that names no\n" +
	"tool is unverified: say so in your RCA rather than repeating it as fact."

// Compose appends the delegation section to core when subagents are enabled.
func Compose(core string, subagents bool) string {
	if subagents {
		return core + DelegationSection
	}
	return core
}

// jsTrim is String.prototype.trim: Unicode space plus BOM, but not U+0085.
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r != 0x85 && (unicode.IsSpace(r) || r == 0xfeff) })
}

var coreText = sync.OnceValue(func() string { return jsTrim(shipped.System()) })

// Static is the system prompt: system.md trimmed, plus the delegation section when enabled. It is
// identical for every skill set — skills ride in the first user message, never here.
func Static(subagents bool) string { return Compose(coreText(), subagents) }

// TimeContext is the block of unix timestamps the model passes to time-ranged tools.
func TimeContext(now time.Time) string {
	unixNow := now.UnixMilli() / 1000
	if now.UnixMilli() < 0 && now.UnixMilli()%1000 != 0 {
		unixNow-- // Math.floor
	}
	m30, h1, h6 := unixNow-1800, unixNow-3600, unixNow-21600
	return fmt.Sprintf("[TIME CONTEXT — use these unix timestamps as tool parameters]\n"+
		"unix_now:     %d  (%s)\n"+
		"unix_30m_ago: %d\n"+
		"unix_1h_ago:  %d\n"+
		"unix_6h_ago:  %d\n\n"+
		"Prometheus default 1h range: start=%d end=%d step=60\n"+
		"Prometheus spike  30m range:  start=%d end=%d step=15\n"+
		"Loki default range:           start=%d end=%d",
		unixNow, now.UTC().Format("2006-01-02T15:04:05.000Z"), m30, h1, h6, h1, unixNow, m30, unixNow, m30, unixNow)
}
