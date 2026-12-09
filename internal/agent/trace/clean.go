package trace

import (
	"bytes"
	"encoding/json"
	"strings"
)

// CleanDeep returns v with every string cleaned for Postgres jsonb: `\x00` is dropped and invalid
// UTF-8 becomes U+FFFD (TS: lone surrogates). Either one fails the WHOLE batch insert. It walks the
// JSON shapes (map[string]any, []any, string); the input is not mutated.
func CleanDeep(v any) any {
	switch x := v.(type) {
	case string:
		return strings.ToValidUTF8(strings.ReplaceAll(x, "\x00", ""), "�")
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = CleanDeep(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[CleanDeep(k).(string)] = CleanDeep(e)
		}
		return out
	}
	return v
}

// normalize turns any payload (typed structs included) into plain JSON shapes and cleans it.
// Integers come back as int64 so a payload reads the same before and after the database.
func normalize(payload map[string]any) map[string]any {
	b, err := json.Marshal(payload)
	if err != nil {
		return map[string]any{"error": "unmarshalable payload: " + err.Error()}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return map[string]any{"error": "unreadable payload: " + err.Error()}
	}
	return CleanDeep(numbers(out)).(map[string]any)
}

func numbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	case []any:
		for i, e := range x {
			x[i] = numbers(e)
		}
	case map[string]any:
		for k, e := range x {
			x[k] = numbers(e)
		}
	}
	return v
}
