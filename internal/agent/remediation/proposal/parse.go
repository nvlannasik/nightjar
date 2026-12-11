// Package proposal turns an RCA into at most one structured change proposal (TS
// agent/remediation/proposal.ts): the parser and its schemas, the proposal prompt, the gate that decides
// whether a mention reply deserves a proposal call at all, and the call itself with its re-ask.
package proposal

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// defaultReason is what a proposal carries when the model gave none.
const defaultReason = "proposed by the agent after RCA"

// extract is `text.match(/\{[\s\S]*\}/)` then JSON.parse: first "{" to last "}", the whole slice an object.
func extract(text string) map[string]any {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(text[i : j+1]))
	dec.UseNumber() // 1e400 is Infinity in JS, not a syntax error
	var raw map[string]any
	if dec.Decode(&raw) != nil {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil // `{...} {...}`: JSON.parse rejects trailing content
	}
	return raw
}

// jsLower is String.prototype.toLowerCase for what a model can type here: the full mapping of U+0130
// is "i" + U+0307, which Go's simple mapping lacks.
func jsLower(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "İ", "i̇"))
}

// lowered are the fields Kubernetes names are DNS-1123 for, so an uppercase letter is always the
// model's. `image` is deliberately absent (a tag may carry uppercase) and so is `name` (as in TS).
var lowered = []string{"namespace", "workload", "pod", "container", "node", "host"}

// normalise is the pass before the schemas: kinds and names lowercased, and a null field deleted,
// because null and absent have to mean the same thing (toolParams goes straight to the MCP server).
func normalise(raw map[string]any) {
	if s, ok := raw["kind"].(string); ok {
		raw["kind"] = jsLower(s)
	}
	for _, k := range lowered {
		if s, ok := raw[k].(string); ok {
			raw[k] = jsLower(s)
		}
	}
	for k, v := range raw {
		if v == nil {
			delete(raw, k)
		}
	}
}

// Parse is parseProposal: nil unless the text carries a JSON object naming one whitelisted action
// whose fields validate.
func Parse(text string) *gates.Proposal {
	raw := extract(text)
	if raw == nil {
		return nil
	}
	normalise(raw)
	reason := defaultReason
	if s, ok := raw["reason"].(string); ok && jsstr.Trim(s) != "" {
		reason = jsstr.Trim(s)
	}
	action, _ := raw["action"].(string)
	build := builders[action]
	if build == nil {
		return nil // action null / unknown / non-whitelisted
	}
	p := build(fields(raw), action)
	if p != nil {
		p.Reason = reason
	}
	return p
}
