package tools

import (
	"slices"
	"testing"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

func TestAllMatchesCatalog(t *testing.T) {
	catalog := mcpserver.CatalogNames()
	last := -1
	all := All(mcpserver.Config{EnableWriteTools: true}, Deps{})
	var names []string
	for _, tool := range all {
		names = append(names, tool.Name)
	}
	if !slices.Equal(names, catalog) {
		t.Fatalf("registry is not exactly the %d catalog names in catalog order: got %d", len(catalog), len(names))
	}
	for _, tool := range all {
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
