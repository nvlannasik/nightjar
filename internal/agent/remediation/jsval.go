package remediation

import (
	"math"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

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

// jsNumber is JS Number(v) for a string, number, boolean or null; NaN for anything else.
// shortcut: arrays and objects read as NaN (JS would read [] as 0), only a TS string|number reaches here.
func jsNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case float64:
		return x
	case int:
		return float64(x)
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		if n, ok := jsstr.ToNumber(x); ok {
			return n
		}
	}
	return math.NaN()
}

// truthy is JS truthiness of a decoded JSON value.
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

// lookup is `${m[k]}`: a missing key reads "undefined".
func lookup(m map[string]any, k string) string {
	v, ok := m[k]
	if !ok {
		return "undefined"
	}
	return jsString(v)
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
