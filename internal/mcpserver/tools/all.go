// Package tools assembles the tool families.
package tools

import (
	"sort"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Deps are the shared clients the families need (later tasks add fields).
type Deps struct{}

// All returns every tool, write tools included (the registry hides them unless enabled), in
// catalog order.
func All(cfg mcpserver.Config, d Deps) []mcpserver.Tool {
	var all []mcpserver.Tool
	_, _ = cfg, d // each family adds one line: all = append(all, kubernetes(cfg, d)...)
	pos := map[string]int{}
	for i, n := range mcpserver.CatalogNames() {
		pos[n] = i
	}
	sort.SliceStable(all, func(i, j int) bool { return pos[all[i].Name] < pos[all[j].Name] })
	return all
}
