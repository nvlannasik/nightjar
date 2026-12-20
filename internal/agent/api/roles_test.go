package api

import (
	"os"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestEveryOperationDeclaresARole(t *testing.T) {
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for path, methods := range doc.Paths {
		for method, v := range methods {
			op, isOp := v.(map[string]any)
			if !isOp { // path-level parameters
				continue
			}
			id, _ := op["operationId"].(string)
			if id == "" {
				t.Errorf("%s %s has no operationId", method, path)
				continue
			}
			seen[id] = true
			if _, ok := minRole[id]; !ok {
				t.Errorf("operation %s has no minRole", id)
			}
		}
	}
	for id := range minRole {
		if !seen[id] {
			t.Errorf("minRole has %s, which is not in the spec", id)
		}
	}
}
