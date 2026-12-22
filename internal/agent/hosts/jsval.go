package hosts

import (
	"math"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// The values below come from decoded JSON of other programs (the snapshot, the MCP tools), read the way the
// TS code read them: a field of the wrong type is absent, never an error.

func num(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok && !math.IsInf(f, 0) && !math.IsNaN(f)
}

func mi(v any) int {
	f, _ := num(v)
	return int(vm.JSRound(f / vm.Mib))
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// text is JS String(v) for a field that may be absent (TS wrote String(x) without a default).
func text(m map[string]any, k string) string {
	v, ok := m[k]
	switch {
	case !ok:
		return "undefined"
	case v == nil:
		return "null"
	}
	return jsstr.String(v)
}

// strings is `Array.isArray(v) ? v.map(String) : []`.
func strs(v any) []string {
	out := []string{}
	for _, e := range list(v) {
		if e == nil {
			out = append(out, "null")
		} else {
			out = append(out, jsstr.String(e))
		}
	}
	return out
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

var quantity = regexp.MustCompile(`^([0-9.]+)\s*(Ki|Mi|Gi|Ti|K|M|G)?$`)

var quantityUnit = map[string]float64{"Ki": 1.0 / 1024, "Mi": 1, "Gi": 1024, "Ti": 1024 * 1024, "K": 1000 / vm.Mib, "M": 1e6 / vm.Mib, "G": 1e9 / vm.Mib}

// toMi reads "1126100Ki", "700Mi", "1.5Gi", "2048" (bytes) or a number of bytes as MiB; false when it is
// not a quantity. TS returned NaN for "1.2.3"; that is "not a quantity" here.
func toMi(q any) (int, bool) {
	switch x := q.(type) {
	case float64:
		return int(vm.JSRound(x / vm.Mib)), true
	case string:
		m := quantity.FindStringSubmatch(strings.TrimSpace(x))
		if m == nil {
			return 0, false
		}
		n, ok := jsstr.ToNumber(m[1])
		if !ok {
			return 0, false
		}
		if m[2] == "" {
			return int(vm.JSRound(n / vm.Mib)), true
		}
		return int(vm.JSRound(n * quantityUnit[m[2]])), true
	}
	return 0, false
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

// jsNumber is Number(v) kept when finite: a number, a numeric string, null (0) or a boolean.
func jsNumber(v any) (float64, bool) {
	var f float64
	switch x := v.(type) {
	case nil:
	case float64:
		f = x
	case bool:
		if x {
			f = 1
		}
	case string:
		var ok bool
		if f, ok = jsstr.ToNumber(x); !ok {
			return 0, false
		}
	default:
		return 0, false // an array or object: NaN, or a number string we do not read
	}
	return f, !math.IsInf(f, 0) && !math.IsNaN(f)
}
