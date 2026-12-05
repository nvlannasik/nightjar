package mcpserver

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Args are validated tool arguments (the JSON object, decoded; numbers are float64).
type Args map[string]any

// Str returns a string argument, or "".
func (a Args) Str(k string) string { s, _ := a[k].(string); return s }

// Int returns a numeric argument truncated to int.
func (a Args) Int(k string) (int, bool) {
	f, ok := a[k].(float64)
	return int(f), ok
}

// Bool returns a boolean argument.
func (a Args) Bool(k string) (bool, bool) { b, ok := a[k].(bool); return b, ok }

// Strings returns the string elements of an array argument.
func (a Args) Strings(k string) []string {
	out := []string{}
	arr, _ := a[k].([]any)
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ValidateArgs checks raw (a JSON object; empty/null counts as {}) against the subset of JSON
// Schema that jsonSchemaToZod supports and returns the parsed arguments. Issues read
// "<path>: <zod 4 message>" joined by "; ", exactly as the TypeScript server words them.
// Unknown keys are dropped, as zod's object() does.
func ValidateArgs(schema, raw json.RawMessage) (Args, error) {
	var in any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("(args): invalid JSON: %w", err)
		}
	}
	if in == nil {
		in = map[string]any{}
	}
	obj, ok := in.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("(args): Invalid input: expected object, received %s", kindOf(in))
	}
	props, required := schemaProps(schema)
	args := Args{}
	var issues []string
	for _, p := range props {
		v, present := obj[p.name]
		if !present {
			if required[p.name] {
				issues = append(issues, p.name+": "+p.mismatch(nil, false))
			}
			continue
		}
		out, bad := p.check(v)
		if bad != "" {
			issues = append(issues, bad)
			continue
		}
		args[p.name] = out
	}
	if len(issues) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(issues, "; "))
	}
	return args, nil
}

type prop struct {
	name, typ, itemType string
	enum                []string
	hasEnum             bool
}

// schemaProps returns the properties in schema order and the required set.
func schemaProps(schema json.RawMessage) ([]prop, map[string]bool) {
	required := map[string]bool{}
	root, err := decodeOrdered(schema)
	o, _ := root.(*orderedObj)
	if err != nil || o == nil {
		return nil, required
	}
	if req, ok := o.vals["required"].([]any); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				required[s] = true
			}
		}
	}
	po, _ := o.vals["properties"].(*orderedObj)
	if po == nil {
		return nil, required
	}
	var props []prop
	for _, k := range po.keys {
		props = append(props, parseProp(k, po.vals[k]))
	}
	return props, required
}

func (p prop) check(v any) (any, string) {
	switch {
	case p.typ == "number":
		return scalar(p.name, v, isNumber, "number")
	case p.typ == "boolean":
		if _, ok := v.(bool); ok {
			return v, ""
		}
		return nil, p.name + ": " + p.mismatch(v, true)
	case p.hasEnum:
		if s, ok := v.(string); ok && contains(p.enum, s) {
			return v, ""
		}
		return nil, p.name + ": " + p.enumMessage()
	case p.typ == "array":
		return p.checkArray(v)
	}
	return scalar(p.name, v, isString, "string")
}

func (p prop) checkArray(v any) (any, string) {
	if s, ok := v.(string); ok { // a small model sends "" or "a": absorbed, as z.preprocess did
		v = []any{}
		if s != "" {
			v = []any{s}
		}
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, p.name + ": " + p.mismatch(v, true)
	}
	want, test := "string", isString
	if p.itemType == "number" {
		want, test = "number", isNumber
	}
	var bad []string
	for i, e := range arr {
		if !test(e) {
			bad = append(bad, fmt.Sprintf("%s.%d: Invalid input: expected %s, received %s", p.name, i, want, kindOf(e)))
		}
	}
	if len(bad) > 0 {
		return nil, strings.Join(bad, "; ")
	}
	return arr, ""
}

func (p prop) want() string {
	switch {
	case p.typ == "number":
		return "number"
	case p.typ == "boolean":
		return "boolean"
	case p.hasEnum:
		return "enum"
	case p.typ == "array":
		return "array"
	}
	return "string"
}

func (p prop) mismatch(v any, present bool) string {
	got := "undefined"
	if present {
		got = kindOf(v)
	}
	if p.hasEnum && p.typ != "number" && p.typ != "boolean" {
		return p.enumMessage()
	}
	return fmt.Sprintf("Invalid input: expected %s, received %s", p.want(), got)
}

func (p prop) enumMessage() string {
	q := make([]string, len(p.enum))
	for i, e := range p.enum {
		b, _ := json.Marshal(e)
		q[i] = string(b)
	}
	return "Invalid option: expected one of " + strings.Join(q, "|")
}

func scalar(name string, v any, ok func(any) bool, want string) (any, string) {
	if ok(v) {
		return v, ""
	}
	return nil, fmt.Sprintf("%s: Invalid input: expected %s, received %s", name, want, kindOf(v))
}

func isNumber(v any) bool { _, ok := v.(float64); return ok }
func isString(v any) bool { _, ok := v.(string); return ok }

func contains(s []string, x string) bool {
	for _, e := range s {
		if e == x {
			return true
		}
	}
	return false
}

// kindOf names a decoded JSON value the way zod's "received" does.
func kindOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	}
	return "unknown"
}

func parseProp(name string, v any) prop {
	p := prop{name: name}
	m, ok := v.(*orderedObj)
	if !ok {
		return p
	}
	p.typ, _ = m.vals["type"].(string)
	if e, ok := m.vals["enum"].([]any); ok {
		p.hasEnum = true
		for _, x := range e {
			s, _ := x.(string)
			p.enum = append(p.enum, s)
		}
	}
	if it, ok := m.vals["items"].(*orderedObj); ok {
		p.itemType, _ = it.vals["type"].(string)
	}
	return p
}

// PositiveInt is zod's number().int().positive() for an optional argument.
func PositiveInt(a Args, key string, def int) (int, error) {
	f, ok := a[key].(float64)
	switch {
	case !ok:
		return def, nil
	case f != math.Trunc(f):
		return 0, &ValidationError{Msg: key + ": Invalid input: expected int, received number"}
	case f <= 0:
		return 0, &ValidationError{Msg: key + ": Too small: expected number to be >0"}
	}
	return int(f), nil
}
