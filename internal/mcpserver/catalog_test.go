package mcpserver

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Guards a mis-merged capture: the advertised schema is the raw one plus "$schema".
func TestCatalogIntegrity(t *testing.T) {
	loadCatalog()
	if len(catalogList) != 67 {
		t.Fatalf("%d entries, want 67", len(catalogList))
	}
	writes, seen := 0, map[string]bool{}
	for _, e := range catalogList {
		if seen[e.Name] {
			t.Errorf("duplicate %s", e.Name)
		}
		seen[e.Name] = true
		if e.Write {
			writes++
		}
		var raw, adv map[string]any
		if json.Unmarshal(e.InputSchema, &raw) != nil || json.Unmarshal(e.AdvertisedSchema, &adv) != nil {
			t.Fatalf("%s: bad schema JSON", e.Name)
		}
		delete(adv, "$schema")
		if !reflect.DeepEqual(raw, adv) {
			t.Errorf("%s: advertisedSchema minus $schema != inputSchema", e.Name)
		}
	}
	if writes != 11 {
		t.Errorf("%d write tools, want 11", writes)
	}
}

func TestDefFillsFromCatalogAndPanicsOnUnknown(t *testing.T) {
	first := CatalogNames()[0]
	tool := Def(first, nil)
	if tool.Name != first || tool.Description == "" || len(tool.InputSchema) == 0 || len(tool.AdvertisedSchema) == 0 {
		t.Errorf("incomplete: %+v", tool)
	}
	defer func() {
		if recover() == nil {
			t.Error("unknown name must panic")
		}
	}()
	Def("no_such_tool", nil)
}

func TestConfigDefaults(t *testing.T) {
	c := LoadConfig()
	if c.Transport != "stdio" || c.HandlerTimeout().Seconds() != 35 || c.MaxScaleDelta != 5 || c.MinOrphanAgeDays != 14 ||
		c.Prometheus.URL != "http://localhost:9090" || c.SQS.ResponseQueue != "devops-mcp-response.fifo" || c.EnableWriteTools {
		t.Errorf("%+v", c)
	}
	t.Setenv("MCP_ENABLE_WRITE_TOOLS", "true")
	t.Setenv("UPSTREAM_TIMEOUT_SECONDS", "10")
	if c := LoadConfig(); !c.EnableWriteTools || c.HandlerTimeout().Seconds() != 15 {
		t.Errorf("%+v", c)
	}
}
