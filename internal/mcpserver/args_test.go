package mcpserver

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const probeSchema = `{"type":"object","properties":{"namespace":{"type":"string"},"filter":{"type":"array","items":{"type":"string"}}},"required":["namespace"]}`

func TestValidateArgsCoercesStringToArray(t *testing.T) {
	for in, want := range map[string][]string{`"a"`: {"a"}, `""`: {}, `["x","y"]`: {"x", "y"}} {
		a, err := ValidateArgs(json.RawMessage(probeSchema), json.RawMessage(`{"namespace":"x","filter":`+in+`}`))
		if err != nil || !reflect.DeepEqual(a.Strings("filter"), want) {
			t.Errorf("filter %s: got %v err %v, want %v", in, a.Strings("filter"), err, want)
		}
	}
}

// Messages are zod 4's, captured from the TypeScript server's invokeTool.
func TestValidateArgsRejectsWrongTypes(t *testing.T) {
	schema := `{"properties":{"a":{"type":"string"},"n":{"type":"number"},"b":{"type":"boolean"},"e":{"type":"string","enum":["x","y"]},"l":{"type":"array","items":{"type":"string"}},"m":{"type":"array","items":{"type":"number"}}},"required":["a","n","b","e","l","m"]}`
	cases := []struct{ name, in, want string }{
		{"missing", `{}`, `a: Invalid input: expected string, received undefined; n: Invalid input: expected number, received undefined; b: Invalid input: expected boolean, received undefined; e: Invalid option: expected one of "x"|"y"; l: Invalid input: expected array, received undefined; m: Invalid input: expected array, received undefined`},
		{"wrong", `{"a":1,"n":"5","b":"t","e":"z","l":[1],"m":["a"]}`, `a: Invalid input: expected string, received number; n: Invalid input: expected number, received string; b: Invalid input: expected boolean, received string; e: Invalid option: expected one of "x"|"y"; l.0: Invalid input: expected string, received number; m.0: Invalid input: expected number, received string`},
		{"null", `{"a":null,"n":null,"b":null,"e":null,"l":null,"m":null}`, `a: Invalid input: expected string, received null; n: Invalid input: expected number, received null; b: Invalid input: expected boolean, received null; e: Invalid option: expected one of "x"|"y"; l: Invalid input: expected array, received null; m: Invalid input: expected array, received null`},
		{"object for array", `{"a":"s","n":1,"b":true,"e":"x","l":{},"m":[1]}`, `l: Invalid input: expected array, received object`},
		{"not an object", `"str"`, `(args): Invalid input: expected object, received string`},
		{"array not object", `[1]`, `(args): Invalid input: expected object, received array`},
	}
	for _, c := range cases {
		_, err := ValidateArgs(json.RawMessage(schema), json.RawMessage(c.in))
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: got %v, want %s", c.name, err, c.want)
		}
	}
}

func TestValidateArgsEnforcesRequiredAndEnum(t *testing.T) {
	a, err := ValidateArgs(json.RawMessage(`{"properties":{"k":{"type":"string","enum":["a","b"]},"o":{"type":"number"}},"required":["k"]}`), json.RawMessage(`{"k":"b","extra":1}`))
	if err != nil || a.Str("k") != "b" || len(a) != 1 {
		t.Fatalf("got %v %v (unknown keys must be dropped, optional absent)", a, err)
	}
	if _, ok := a.Int("o"); ok {
		t.Error("optional absent must not be present")
	}
	if _, err := ValidateArgs(json.RawMessage(probeSchema), nil); err == nil || !strings.HasPrefix(err.Error(), "namespace:") {
		t.Errorf("empty args must fail on the required key, got %v", err)
	}
}

func TestArgsAccessors(t *testing.T) {
	a, err := ValidateArgs(json.RawMessage(`{"properties":{"n":{"type":"number"},"b":{"type":"boolean"}}}`), json.RawMessage(`{"n":7,"b":true}`))
	n, nok := a.Int("n")
	b, bok := a.Bool("b")
	if err != nil || n != 7 || !nok || !b || !bok {
		t.Fatalf("got %v %v", a, err)
	}
}
