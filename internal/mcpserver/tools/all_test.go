package tools

import (
	"slices"
	"testing"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Task 17 tightens this to "All == all 67 names in order".
func TestAllMatchesCatalog(t *testing.T) {
	catalog := mcpserver.CatalogNames()
	last := -1
	for _, tool := range All(mcpserver.Config{EnableWriteTools: true}, Deps{}) {
		i := slices.Index(catalog, tool.Name)
		if i < 0 {
			t.Fatalf("%s is not in the catalog", tool.Name)
		}
		if i <= last {
			t.Errorf("%s is out of catalog order", tool.Name)
		}
		last = i
		if want := mcpserver.Def(tool.Name, nil); want.Write != tool.Write || string(want.InputSchema) != string(tool.InputSchema) {
			t.Errorf("%s differs from its catalog entry", tool.Name)
		}
	}
}
