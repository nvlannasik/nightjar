package jsstr

import "strings"

// String is JS String(v) for a decoded JSON value, with null and absent read as "" (the `?? ""` every
// caller wrote): a number in JS's shortest form, an array joined by "," (a null element empty), an
// object "[object Object]".
func String(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return NumberString(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = String(e)
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}
