package blocks

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

var severityEmoji = map[string]string{"critical": "🔴", "high": "🟠", "medium": "🟡", "low": "🟢"}

// RunFooter is what a run measured: the footer line is built from it, never parsed back out of the
// reply, and appended as its own context block, because ExtractSection reads a section to END OF
// TEXT and a footer glued onto the reply would be swallowed into Confidence.
type RunFooter struct {
	DurationMs int64
	Rounds     int
	ToolCalls  int
	Model      string
	Backend    string
	Route      string // "light" | "heavy"
	// Descended is the router's `descend` reason: why a heavy run was answered on the light route.
	Descended string
	// Cluster is the multi-cluster badge (on the footer and the card header); ViaBridge adds "(bridge)".
	Cluster   string
	ViaBridge bool
}

// FormatDuration is formatDuration: a run's wall-clock time in the units a reader thinks in. Under
// 10 s keeps one decimal, tested on the value that would be PRINTED (9.999 s prints `10s`, not
// `10.0s`); a zero unit is dropped (`2m`, `1h 9s`).
func FormatDuration(ms float64) string {
	total := math.Max(0, ms) / 1000
	if oneDp := math.Floor(total*10+0.5) / 10; oneDp < 10 {
		return strconv.FormatFloat(oneDp, 'f', 1, 64) + "s"
	}
	whole := int(math.Floor(total + 0.5))
	var parts []string
	if h := whole / 3600; h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
	}
	if m := whole % 3600 / 60; m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	if s := whole % 60; s > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
	}
	return strings.Join(parts, " ")
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// FormatRunFooter is formatRunFooter. Backend is the name given in the routes, Model what actually
// ran: both, when they differ. An empty string is "absent" (TS tells undefined from "").
func FormatRunFooter(m RunFooter) string {
	parts := []string{"⏱ " + FormatDuration(float64(m.DurationMs))}
	engine := m.Model
	switch {
	case m.Model != "" && m.Backend != "" && m.Model != m.Backend:
		engine = m.Backend + " (" + m.Model + ")"
	case m.Model == "":
		engine = m.Backend
	}
	if engine != "" {
		s := "🧠 " + engine
		if m.Route != "" {
			s += " · " + m.Route
		}
		if m.Descended != "" {
			s += " (" + m.Descended + ")"
		}
		parts = append(parts, s)
	}
	parts = append(parts, plural(m.Rounds, "round"))
	if m.ToolCalls > 0 {
		parts = append(parts, plural(m.ToolCalls, "tool call"))
	}
	if m.Cluster != "" {
		s := "cluster " + m.Cluster
		if m.ViaBridge {
			s += " (bridge)"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " · ")
}

var (
	commandDump = regexp.MustCompile(jsstr.CaseFoldASCII(`\bkubectl` + sp + `+(?:rollout|scale|set|patch|delete|apply|edit)\b|\bhelm` + sp + `+(?:upgrade|rollback|uninstall)\b`))
	leakMarkers = []*regexp.Regexp{
		regexp.MustCompile(jsstr.CaseFoldASCII(`impact if unresolved`)),
		regexp.MustCompile(jsstr.CaseFoldASCII(`confidence:` + sp + "*[`*]?" + sp + `*(?:high|medium|low)`)),
		regexp.MustCompile(jsstr.CaseFoldASCII(`ruled out`)),
		regexp.MustCompile(jsstr.CaseFoldASCII(`immediate:[\s\S]{0,400}short-term:`)),
	}
)

const sp = "[" + jsstr.SpaceClass + "]"

// LeaksRcaStructure is leaksRcaStructure: a conversation reply that leaked RCA-template SECTIONS
// without the Severity label IsRCAResponse keys on. Two or more distinct markers, or a mutating
// kubectl/helm dump (execution goes through the approval card, never the user's terminal).
func LeaksRcaStructure(text string) bool {
	u := rcatext.Units(text) // the {0,400} window counts UTF-16 units
	if commandDump.MatchString(u) {
		return true
	}
	n := 0
	for _, m := range leakMarkers {
		if m.MatchString(u) {
			n++
		}
	}
	return n >= 2
}

// confidenceRE: `*📈 Confidence:* `High` — because`. Group 1 the level, group 3 the explanation.
var confidenceRE = regexp.MustCompile(jsstr.CaseFoldASCII(`\*[^*]*Confidence[^*]*\*[^` + "`" + `]*` + "`([^`]+)`" + `[^—–\n]*(—|–)?` + sp + `*([^\n]+)?`))

// BuildRcaBlocks is the card for an alert or mention answer: RcaCard with the footer built from meta
// (none when meta is the zero value) and meta.Cluster as the header badge.
func BuildRcaBlocks(answer string, meta RunFooter) []Block {
	footer := ""
	if meta != (RunFooter{}) {
		footer = FormatRunFooter(meta)
	}
	return RcaCard(answer, footer, meta.Cluster)
}

// RcaCard is buildRcaBlocks. footer and cluster are each optional (""): the alert path can badge a
// cluster on a run that has no footer. Sections are extracted by label, never by position, so an RCA
// written before TL;DR existed still renders, in the on-call reading order: what is broken, why it
// matters, what to do, and only then the argument behind it. One divider per section, pushed inside
// each branch so it cannot dangle. Keep the order in step with prompts/skills/rca-format.md.
func RcaCard(answer, footer, cluster string) []Block {
	emoji, label := "⚪", "Unknown"
	if sev := rcatext.ParseSeverity(answer); sev != "" {
		emoji, label = severityEmoji[sev], strings.ToUpper(sev[:1])+sev[1:]
	}
	title := emoji + " " + label + " Severity Incident"
	if cluster != "" {
		title += " · ☸ " + cluster
	}
	blocks := []Block{Header(title), Divider()}

	add := func(label, heading string, asTable func(string) (Block, bool)) {
		body, ok := rcatext.ExtractSection(answer, label)
		if !ok {
			return
		}
		if asTable != nil {
			if t, ok := asTable(body); ok {
				blocks = append(blocks, Section(heading)...)
				blocks = append(blocks, t, Divider())
				return
			}
		}
		blocks = append(blocks, Section(heading+"\n"+body)...)
		blocks = append(blocks, Divider())
	}
	add("TL;DR", "*⚡ TL;DR*", nil)
	add("Impact", "*⚠️ Impact if Unresolved*", nil)
	// Recommended Actions and Evidence become Block Kit tables when the section is really a list of
	// findings; the bullet list is the fallback they keep.
	add("Recommended Actions", "*🔧 Recommended Actions*", ActionsTable)
	add("Runbook", "*🧭 Runbook*", nil)
	add("Root Cause", "*📍 Root Cause*", nil)
	add("Evidence", "*📊 Evidence*", EvidenceTable)
	add("Ruled Out", "*🚫 Ruled Out*", nil)

	if m := confidenceRE.FindStringSubmatch(answer); m != nil {
		text := "*📈 Confidence:* `" + jsstr.Trim(m[1]) + "`"
		if expl := jsstr.Trim(m[3]); expl != "" {
			text += " — " + expl
		}
		blocks = append(blocks, Section(text)...)
	}
	// nothing parsed: the raw text, still split, since an unparsed RCA is the longest thing built here
	if len(blocks) <= 2 {
		return Section(answer)
	}
	if footer != "" {
		blocks = append(blocks, Context(footer))
	}
	return blocks
}
