package api

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// schemaKeys are the keywords of an OpenAPI 3.0 schema object. A comma in an unquoted description inside a flow
// mapping ({type: string, description: a, b}) ends the value and turns the rest into a key of its own, which the
// parse accepts and the generator silently drops; this list is what catches it.
var schemaKeys = []string{"type", "format", "description", "nullable", "enum", "required", "properties", "items", "additionalProperties",
	"allOf", "anyOf", "oneOf", "not", "$ref", "default", "example", "title", "readOnly", "writeOnly", "deprecated", "discriminator", "xml",
	"externalDocs", "multipleOf", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "minLength", "maxLength", "pattern",
	"minItems", "maxItems", "uniqueItems", "minProperties", "maxProperties"}

func TestEverySchemaKeyIsAnOpenAPIKeyword(t *testing.T) {
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var bad []string
	var schema func(path string, v any)
	schema = func(path string, v any) {
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		for k, e := range m {
			here := path + "." + k
			switch k {
			case "properties":
				if props, ok := e.(map[string]any); ok {
					for name, p := range props {
						schema(here+"."+name, p)
					}
				}
			case "items", "additionalProperties", "not":
				schema(here, e)
			case "allOf", "anyOf", "oneOf":
				if l, ok := e.([]any); ok {
					for i, s := range l {
						schema(fmt.Sprintf("%s[%d]", here, i), s)
					}
				}
			default:
				if !slices.Contains(schemaKeys, k) && !strings.HasPrefix(k, "x-") {
					bad = append(bad, here)
				}
			}
		}
	}
	// every other schema is reached through a key named "schema" (a parameter, a media type); components.schemas by name
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if k == "schema" {
					schema(path+".schema", e)
				} else {
					walk(path+"."+k, e)
				}
			}
		case []any:
			for i, e := range x {
				walk(fmt.Sprintf("%s[%d]", path, i), e)
			}
		}
	}
	comps, _ := doc["components"].(map[string]any)
	for name, s := range comps["schemas"].(map[string]any) {
		schema("components.schemas."+name, s)
	}
	delete(doc, "components")
	walk("", doc)
	slices.Sort(bad)
	if len(bad) > 0 {
		t.Errorf("keys that are no OpenAPI keyword (an unquoted comma in a description?):\n%s", strings.Join(bad, "\n"))
	}
}
