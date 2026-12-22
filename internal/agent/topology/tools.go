package topology

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// Tool is one MCP tool. Write is the agent's own predicate for "this can change the cluster" (its write path
// is gated on a description starting [WRITE]), read back so the page cannot disagree with it.
type Tool struct {
	Name    string  `json:"name"`
	Write   bool    `json:"write"`
	Summary *string `json:"summary"`
}

// Capability is a family of tools the MCP server told us it exposes. Not a connection: the agent does not
// know the server's own Prometheus URL, only the tool list it received.
type Capability struct {
	Name  string `json:"name"`
	Tools []Tool `json:"tools"`
}

const (
	writePrefix = "[WRITE]"
	// agentFamily holds the five tools the agent adds itself. By prefix they would make a one-tool family each.
	agentFamily = "agent"
	maxSummary  = 160
)

var agentTools = []string{vm.RestartTool, vm.SnapshotTool, vm.HistoryTool, vm.JournalTool, vm.BalanceTool}

// summaryOf is a description's first sentence without the write marker, capped: a hover title, not a doc.
func summaryOf(d string) *string {
	text := strings.Join(strings.Fields(strings.TrimPrefix(d, writePrefix)), " ")
	if text == "" {
		return nil
	}
	for i := 1; i < len(text); i++ {
		if text[i] == ' ' && strings.IndexByte(".!?", text[i-1]) >= 0 {
			text = text[:i]
			break
		}
	}
	if r := []rune(text); len(r) > maxSummary {
		text = string(r[:maxSummary-3]) + "…"
	}
	return &text
}

// Families groups tools by the prefix before the first underscore (k8s_list_pods is k8s): no table, so a
// domain the server grows tomorrow appears on its own. Sorted by size, then name, so two renders agree.
func Families(tools []wire.ToolDefinition) []Capability {
	by := map[string][]Tool{}
	for _, t := range tools {
		fam := t.Name
		if i := strings.IndexByte(t.Name, '_'); i > 0 { // i > 0: a leading _ has no prefix to speak of
			fam = t.Name[:i]
		}
		if slices.Contains(agentTools, t.Name) {
			fam = agentFamily
		}
		by[fam] = append(by[fam], Tool{Name: t.Name, Write: strings.HasPrefix(t.Description, writePrefix), Summary: summaryOf(t.Description)})
	}
	out := make([]Capability, 0, len(by))
	for name, ts := range by {
		slices.SortFunc(ts, func(a, b Tool) int { return cmp.Compare(a.Name, b.Name) })
		out = append(out, Capability{Name: name, Tools: ts})
	}
	slices.SortFunc(out, func(a, b Capability) int {
		return cmp.Or(cmp.Compare(len(b.Tools), len(a.Tools)), cmp.Compare(a.Name, b.Name))
	})
	return out
}
