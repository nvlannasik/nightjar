package gates

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/quantity"
)

// RecommendationRows is the `recommendations` rows out of a k8s_recommend_resources result, ok=false
// when unreadable. The real response is an object whose `recommendations` array is followed by
// `idleWorkloads: [...]`: slicing from the first `[` to the last `]` spans two arrays and never
// parses (found 2026-11-12, both guards failed open on every live call while bare-array tests stayed
// green). So: the array after the `recommendations` key (the first array when there is no such key),
// cut at ITS closing bracket with strings skipped. Text around the JSON is tolerated.
func RecommendationRows(raw string) ([]any, bool) {
	from := 0
	if key := strings.Index(raw, `"recommendations"`); key >= 0 {
		from = key
	}
	rel := strings.Index(raw[from:], "[")
	if rel < 0 {
		return nil, false
	}
	start := from + rel
	depth, inString := 0, false
	for i := start; i < len(raw); i++ {
		ch := raw[i]
		switch {
		case inString && ch == '\\':
			i++
		case inString:
			inString = ch != '"'
		case ch == '"':
			inString = true
		case ch == '[':
			depth++
		case ch == ']':
			if depth--; depth == 0 {
				var v any
				if json.Unmarshal([]byte(raw[start:i+1]), &v) != nil {
					return nil, false
				}
				rows, ok := v.([]any)
				return rows, ok
			}
		}
	}
	return nil, false
}

// flagsOf is the string flags of a row; a flags value that is not an array is none.
func flagsOf(row map[string]any) []string {
	var out []string
	flags, _ := row["flags"].([]any)
	for _, f := range flags {
		if s, ok := f.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

var oomKill = regexp.MustCompile(jsstr.CaseFoldASCII(`\b(oomkill\w*|out of memory|exit ?code\W{0,3}137)\b`))

// OOMShrinkRefusal refuses a memory limit that does not rise for a container the kernel killed AT its
// limit (bench A02), and a raise below what the server sizes a killed container to (bench 2026-11-12).
// `observed` is the evidence text read so far, "" when none. Reads recommendations[].flags,
// .current.memoryLimit and .recommended.memoryLimit of the real response; an older server sends no
// flag and the second half says nothing.
func OOMShrinkRefusal(action string, params map[string]any, recommendations, observed string) string {
	if action != "k8s_set_resources" {
		return ""
	}
	workload, container := str(params, "name"), str(params, "container")
	limitText, isStr := params["memory_limit"].(string)
	if !isStr || workload == "" {
		return ""
	}
	proposed, ok := quantity.Parse(limitText)
	if !ok {
		return ""
	}
	items, ok := RecommendationRows(recommendations)
	if !ok {
		return ""
	}
	var row map[string]any
	if rows := matchRows(items, workload, container); len(rows) > 0 {
		row = rows[0]
	}
	killed := slices.Contains(flagsOf(row), "oom_killed")
	if !killed && (observed == "" || !oomKill.MatchString(observed)) {
		return ""
	}
	configured, ok := obj(row["current"])["memoryLimit"].(string)
	if !ok {
		return ""
	}
	limit, ok := quantity.Parse(configured)
	if !ok {
		return ""
	}
	if proposed <= limit {
		kind := "a LOWER one"
		if proposed == limit {
			kind = "the same limit"
		}
		return fmt.Sprintf("`%s` was OOMKilled at its memory limit of %s, and this proposal sets "+
			"memory_limit=%s — %s. An OOMKill means "+
			"the container needed more than the limit allows; usage read before the kill is not its peak. The "+
			"resize that addresses it raises the limit above %s.", workload, configured, limitText, kind, configured)
	}
	floorText, ok := obj(row["recommended"])["memoryLimit"].(string)
	if !killed || !ok {
		return ""
	}
	if floor, ok := quantity.Parse(floorText); !ok || proposed >= floor {
		return ""
	}
	return fmt.Sprintf("`%s` was OOMKilled at its memory limit of %s, and this proposal raises it only to "+
		"%s. Usage read before a kill is capped by the limit that kills — it is not the peak, so a "+
		"limit sized from it is sized from the fault and the container is killed again. `k8s_recommend_resources` "+
		"sizes a killed container from its limit instead: %s. Propose memory_limit=%s or more — "+
		"or, when the change timeline shows the limit was lowered, the value the workload ran on before.",
		workload, configured, limitText, floorText, floorText)
}
