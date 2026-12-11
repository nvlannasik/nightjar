// Package gates holds the pure refusal functions between a model's remediation proposal and an
// approval card (TS agent/remediation/{noop-guard,rollback-gate,node-gate}.ts). Each takes the
// proposal and the evidence text and returns a refusal reason, or "" when it does not refuse. They
// only ever ADD a refusal: anything unreadable refuses nothing.
package gates

import (
	"math"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Proposal is the TS Proposal: at most one whitelisted action the model proposes. The workload kind
// is not a field, it is ToolParams["kind"] as in TS.
type Proposal struct {
	Action    string
	Namespace string
	Name      string
	Reason    string
	// ToolParams is the exact MCP tool input (dry_run added by callers).
	ToolParams map[string]any
	// Summary is the human-readable one-liner for the approval card and result messages.
	Summary string
	// Quarantine marks a scale-to-zero, set once here so no call site re-derives it from replicas == 0.
	Quarantine bool
}

// str is `typeof params[k] === "string" ? params[k] : ""`.
func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// obj is v when it is a JSON object (a JS value whose property reads can succeed), else nil.
func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// jsString is JS String(v) for a decoded JSON value; an array joins its items with null as "".
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case float64:
		return jsstr.NumberString(x)
	case int:
		return jsstr.NumberString(float64(x))
	case bool:
		if x {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				parts[i] = jsString(e)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// lookup is `${m[k]}`: a missing key reads "undefined".
func lookup(m map[string]any, k string) string {
	v, ok := m[k]
	if !ok {
		return "undefined"
	}
	return jsString(v)
}

// numberOf is JS Number(v) for a decoded JSON value; ok=false is NaN.
func numberOf(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, true
	case float64:
		return x, !math.IsNaN(x)
	case int:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		return jsstr.ToNumber(x)
	case []any:
		return jsstr.ToNumber(jsString(x))
	}
	return 0, false
}

// finite is Number(s) that is neither NaN nor infinite, for a revision string.
func finite(s string) (float64, bool) {
	f, ok := jsstr.ToNumber(s)
	return f, ok && !math.IsInf(f, 0)
}

// truthy is JS truthiness for a decoded JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true
}
