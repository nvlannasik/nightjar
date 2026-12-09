package loop

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// WindowParams ask for MORE of the same thing rather than for a different thing (live 2026-09-22:
// `k8s_get_pod_logs` four rounds running with tail_lines 200, 10, 200, 200). They are out of the
// key, and the memo carries the window it fetched: a narrower request is served from a wider
// result, a wider one re-runs.
var WindowParams = []string{"tail_lines", "since_seconds", "limit"}

// WindowOf is the size of what was asked for, in WindowParams order; absent = the server's default, 0.
func WindowOf(input map[string]any) []float64 {
	out := make([]float64, len(WindowParams))
	for i, k := range WindowParams {
		out[i] = jsNumberOr0(input[k])
	}
	return out
}

// jsNumberOr0 is `typeof v === "number" ? v : Number(v) || 0`. Only the scalar types a JSON body
// holds are read; a nested object or array is 0 here (JS would coerce an array to its number).
func jsNumberOr0(v any) float64 {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case json.Number:
		f, _ = x.Float64()
	case bool:
		if x {
			f = 1
		}
	case string:
		f, _ = jsstr.ToNumber(x)
	}
	if math.IsNaN(f) {
		return 0
	}
	return f
}

// MemoCovers reports whether a memoised result already contains what this call asks for.
func MemoCovers(cached, asked []float64) bool {
	for i, v := range asked {
		var c float64
		if i < len(cached) {
			c = cached[i]
		}
		if c < v {
			return false
		}
	}
	return true
}

// MemoResult is a memoised tool call's outcome; Result blocks until the call has finished.
type MemoResult interface{ Result() (string, error) }

// MemoValue is a finished MemoResult.
type MemoValue struct {
	Text string
	Err  error
}

// Result returns the value.
func (m MemoValue) Result() (string, error) { return m.Text, m.Err }

// ToolCallKey is the identity of a tool call, for the per-investigation memo and (byte for byte) the
// replay harness's tool-match key. Scalars are stringified and object keys sorted, so
// `{"start":1788487759}` and `{"start":"1788487759"}` are ONE call — the pair a live investigation
// produced, where the model read an empty result as a wrong argument TYPE and re-sent every tool
// with the numbers quoted. WindowParams are dropped. The JSON is what JSON.stringify writes: key
// order as a JS object enumerates it (integer-like keys first, ascending), no HTML escaping.
func ToolCallKey(name string, input map[string]any) string {
	rest := make(map[string]any, len(input))
	for k, v := range input {
		rest[k] = v
	}
	for _, k := range WindowParams {
		delete(rest, k)
	}
	var b strings.Builder
	b.WriteString(name)
	b.WriteByte(0)
	writeNorm(&b, rest)
	return b.String()
}

func writeNorm(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case map[string]any:
		writeObject(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeNorm(b, e)
		}
		b.WriteByte(']')
	case []string:
		writeNorm(b, anySlice(x))
	default:
		b.WriteString(jsstr.Quote(scalarString(v)))
	}
}

func anySlice(x []string) []any {
	out := make([]any, len(x))
	for i, s := range x {
		out[i] = s
	}
	return out
}

// scalarString is JS String(v) for a decoded JSON scalar.
func scalarString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return jsstr.NumberString(x)
	case int:
		return jsstr.NumberString(float64(x))
	case int64:
		return jsstr.NumberString(float64(x))
	case json.Number:
		f, _ := x.Float64()
		return jsstr.NumberString(f)
	}
	return fmt.Sprint(v)
}

var arrayIndexRE = regexp.MustCompile(`^(?:0|[1-9][0-9]*)$`)

// arrayIndex is a JS array-index key: a canonical number below 2^32-1, which an object enumerates
// first and in ascending order.
func arrayIndex(k string) (uint64, bool) {
	if !arrayIndexRE.MatchString(k) {
		return 0, false
	}
	n, err := strconv.ParseUint(k, 10, 64)
	return n, err == nil && n < 1<<32-1
}

// less16 is JS `a < b` on strings: by UTF-16 code unit, not by UTF-8 byte.
func less16(a, b string) bool {
	ua, ub := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}

func writeObject(b *strings.Builder, m map[string]any) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// sort by UTF-16 (the TS sort), then stably pull array-index keys to the front, as
	// Object.fromEntries enumerates them
	sort.Slice(keys, func(i, j int) bool { return less16(keys[i], keys[j]) })
	sort.SliceStable(keys, func(i, j int) bool {
		ni, oki := arrayIndex(keys[i])
		nj, okj := arrayIndex(keys[j])
		switch {
		case oki && okj:
			return ni < nj
		default:
			return oki && !okj
		}
	})
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(jsstr.Quote(k))
		b.WriteByte(':')
		writeNorm(b, m[k])
	}
	b.WriteByte('}')
}

var placeholderValueRE = regexp.MustCompile(`^[XY]$`)
var placeholderQueryRE = regexp.MustCompile(`[=~]` + sp + `*"[XY]"`)

// PlaceholderIn finds the placeholders the prompt's example queries use — `{namespace="X", app="Y"}`
// — sent as if they were values (live 2026-09-22, gpt-5-nano: every call went to namespace X). Exact
// and safe to refuse: a Kubernetes name is lowercase DNS-1123, so a bare X or Y can never be one.
// It returns the offending fragment. Map keys are walked in sorted order, so which fragment is
// reported (never whether one is) can differ from TS when a call holds several.
func PlaceholderIn(input any) (string, bool) {
	switch v := input.(type) {
	case string:
		if placeholderValueRE.MatchString(v) {
			return v, true
		}
		if m := placeholderQueryRE.FindString(v); m != "" {
			return m, true
		}
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if hit, ok := PlaceholderIn(v[k]); ok {
				return hit, true
			}
		}
	case []any:
		for _, e := range v {
			if hit, ok := PlaceholderIn(e); ok {
				return hit, true
			}
		}
	}
	return "", false
}

// PlaceholderRefusal is the tool result for a call that sent a placeholder. namespace, when known,
// is quoted back: telling the model to "use the real namespace" was not enough — it answered the
// alert by asking the human which one.
func PlaceholderRefusal(hit, namespace string) string {
	s := "Error: `" + hit + "` is a placeholder copied from the prompt's example queries, not a value — " +
		"nothing in this cluster is called X or Y, so the call would return empty and prove nothing. "
	if namespace != "" {
		s += "Re-issue it with namespace `" + namespace + "`, which is what this alert's labels say. Do NOT ask " +
			"the human which namespace to use — it is already in the alert in front of you."
	} else {
		s += "Re-issue it with the real namespace / workload / service named in the alert or the user's message. " +
			"Do NOT ask the human to supply it — read it from the message you were given."
	}
	return s + " A prior incident that mentions namespace \"X\" is a record of this same mistake, not evidence of a namespace."
}
