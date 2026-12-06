package llm

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/response"
)

func mustMarshal(v any) []byte {
	b, err := response.Marshal(v)
	if err != nil {
		panic(err) // only strings, maps of JSON values and structs of them go in
	}
	return b
}

// digObject is v[keys...] when every step is an object, else nil.
func digObject(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// ExtractText digs the answer out of the Langflow envelope. It errors on any shape it does not
// recognise — a silent "" becomes an empty RCA in Slack — and on error:true, which would
// otherwise be posted dressed as an RCA.
func ExtractText(data any) (string, error) {
	var msg any
	if outs, ok := digObject(data, "outputs").([]any); ok && len(outs) > 0 {
		if inner, ok := digObject(outs[0], "outputs").([]any); ok && len(inner) > 0 {
			msg = digObject(inner[0], "results", "message")
		}
	}
	text, isString := digObject(msg, "text").(string)
	if !isString {
		return "", fmt.Errorf("%s returned no output: %s", abLabel, truncate(string(mustMarshal(data)), 500))
	}
	if digObject(msg, "error") == true {
		return "", fmt.Errorf("%s flow error: %s", abLabel, truncate(text, 500))
	}
	return text, nil
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

var (
	fenceRE    = regexp.MustCompile("(?s)^```(?:json)?\\s*\n?(.*?)\n?```$")
	toolKeyRE  = regexp.MustCompile(`"tool_calls"\s*:`)
	lostBraceE = regexp.MustCompile(`\},\s*"id"\s*:\s*"`)
)

func stripFence(text string) string {
	text = strings.TrimSpace(text)
	if m := fenceRE.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(m[1])
	}
	return text
}

// repairToolCalls puts back an opening brace a model dropped: `..."step":"60"},"id":"c7"`. In
// this schema "id" is only legal directly after `{`, so `},"id":` never occurs in a well-formed
// reply and the repair is unambiguous; a valid array reads `},{"id":` and is left alone.
func repairToolCalls(js string) string {
	return lostBraceE.ReplaceAllLiteralString(js, `},{"id":"`)
}

// ParseReply turns one flow reply into a Response. ok is false for the one case the caller must
// handle rather than post: a reply meant as a tool request that cannot be parsed even after
// repair. Prose — including prose that merely mentions tool_calls — is a finished answer.
func ParseReply(text string) (wire.Response, bool) {
	finished := wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: text}}, StopReason: "end_turn"}
	body := stripFence(text)
	if !strings.HasPrefix(body, "{") && !toolKeyRE.MatchString(body) {
		return finished, true
	}
	var parsed any
	if json.Unmarshal([]byte(body), &parsed) != nil {
		if json.Unmarshal([]byte(repairToolCalls(body)), &parsed) != nil {
			return wire.Response{}, false
		}
		slog.Warn("Repaired a malformed tool_calls reply from the agent builder")
	}
	// Valid JSON that is not a tool request — the RCA itself, or {"need":[…]} — is an answer.
	calls, _ := digObject(parsed, "tool_calls").([]any)
	if len(calls) == 0 {
		return finished, true
	}
	content := make([]wire.ContentBlock, len(calls))
	for i, raw := range calls {
		name, _ := digObject(raw, "name").(string)
		// Ids are positional and ours: a model reusing c3..c6 across rounds would otherwise
		// collide with a live tool_use/tool_result pair and mis-route a result.
		content[i] = wire.ContentBlock{Type: "tool_use", ID: fmt.Sprintf("c%d", i+1), Name: name, Input: toArgs(digObject(raw, "args"))}
	}
	return wire.Response{Content: content, StopReason: "tool_use"}, true
}

// toArgs keeps the block even when args is a JSON string or malformed: dropping it would break
// tool_use/tool_result pairing, and the tool's own schema check tells the model what it got wrong.
func toArgs(args any) map[string]any {
	if s, ok := args.(string); ok {
		var m map[string]any
		if json.Unmarshal([]byte(s), &m) != nil {
			slog.Warn("Tool args arrived as an unparseable string", "args", truncate(s, 200))
			return map[string]any{}
		}
		args = m
	}
	if m, ok := args.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}
