package gates

import (
	"encoding/json"
	"regexp"
	"strings"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// TargetKey is what "the same card" means: the action and the object it acts on, never the parameters.
// A set cluster prefixes the key (multi-cluster: dev and stg can both have a `default/web`); "" keeps
// the single-cluster shape, as TS does for unset, null and "".
func TargetKey(action, namespace, name, cluster string) string {
	key := action + ":" + namespace + "/" + name
	if cluster != "" {
		key = cluster + ":" + key
	}
	return jsLower(key)
}

// BackupFrom pulls `backupManifest` out of a `k8s_delete_orphan` result. It never fails: this runs AFTER
// the object was deleted, so a parse failure costs the backup and must not turn the delete into a failed
// remediation. ok=false on anything unexpected.
func BackupFrom(result string) (map[string]any, bool) {
	var parsed map[string]any
	if json.Unmarshal([]byte(result), &parsed) != nil {
		return nil, false
	}
	m, ok := parsed["backupManifest"].(map[string]any)
	return m, ok
}

var typedRE = regexp.MustCompile(`\[USER MESSAGE — [^\n]*\]\n((?s:.*))$`)

// MentionedText is what the person typed in this thread's mentions: the text after the mention marker's
// line, in every user turn that carries one. Never the agent's own words around it — the cluster note,
// the tour context, an alert's recall block.
func MentionedText(history []wire.Message) string {
	var said []string
	for _, m := range history {
		if m.Role != "user" || m.Content.Blocks != nil {
			continue
		}
		if t := typedRE.FindStringSubmatch(m.Content.Text); t != nil && t[1] != "" {
			said = append(said, t[1])
		}
	}
	return strings.Join(said, "\n")
}

// LastToolResult is the thread's latest result of tool, "" for none (TS lastToolResultIn). A result is
// paired to its tool_use by id: it lives in the user message after the call. For the cluster tour,
// whose tables are built from the inventory the tool returned rather than from the model's prose.
func LastToolResult(history []wire.Message, tool string) string {
	ids := map[string]bool{}
	for _, m := range history {
		for _, b := range m.Content.Blocks {
			if b.Type == "tool_use" && b.Name == tool && b.ID != "" {
				ids[b.ID] = true
			}
		}
	}
	for i := len(history) - 1; i >= 0; i-- {
		bs := history[i].Content.Blocks
		for j := len(bs) - 1; j >= 0; j-- {
			if b := bs[j]; b.Type == "tool_result" && b.ToolUseID != "" && ids[b.ToolUseID] {
				return b.Content
			}
		}
	}
	return ""
}
