// Package llm holds the worker's LLM formats that need more than a straight HTTP post. The
// agent-builder format is a self-service Langflow flow (Chat Input -> Model -> Chat Output) used
// as a transport: the envelope has no tools or system field, so the whole request is flattened
// into one prompt and tool calls come back as JSON inside the answer text.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// toolProtocol is sent on every round that offers tools. Its wording is pinned by recorded probe
// failures (a four-call cap, never asserting what a tool did not return, nothing after the final
// line); do not edit it without the TypeScript twin.
const toolProtocol = `You cannot run tools yourself. The calling agent runs them for you inside the cluster.
Each round you may either ask for tool results, or deliver the final answer.

TO ASK FOR TOOLS — reply with ONLY this JSON. No prose before or after it, no code fence:
{"tool_calls":[{"id":"c1","name":"<tool>","args":{...}}]}
Ask for up to four tools in one reply; they run in parallel. Ask for everything you can
determine now — a round trip is expensive — but never more than four in one reply.

TO FINISH — reply with the final answer as prose, in the format the instructions above give.
Never mix the two: a reply containing that JSON is treated as a tool request and its prose is
discarded.

Stop asking and answer as soon as the evidence supports a conclusion. Never assert what a
tool did not return: if you did not run it, you may not rule it out. Say "inconclusive" and
name what you ruled out rather than filling the template with a cause you cannot show.
Output nothing after the final line of the required format.`

// correction is shown with the model's own unparseable reply when repair could not save it.
const correction = `Your last reply could not be parsed. It was not a valid JSON object of the required shape,
and it was not a final answer either.

Reply again. Either ONLY a JSON object exactly like
{"tool_calls":[{"id":"c1","name":"<tool>","args":{...}}]}
with no prose before or after it, all keys quoted and args a JSON object; or the final answer
as prose with no JSON in it.

This is the only correction you will receive.`

const abLabel = "Agent builder"

// toolSignature renders `name(a, b?) — description`: arg names in schema order, `?` when optional.
func toolSignature(t wire.ToolDefinition) string {
	var schema struct {
		Properties json.RawMessage `json:"properties"`
		Required   []string        `json:"required"`
	}
	_ = json.Unmarshal(t.InputSchema, &schema) // a schema we cannot read is a tool with no args
	required := map[string]bool{}
	for _, r := range schema.Required {
		required[r] = true
	}
	args := []string{}
	for _, k := range objectKeys(schema.Properties) {
		if !required[k] {
			k += "?"
		}
		args = append(args, k)
	}
	return fmt.Sprintf("%s(%s) — %s", t.Name, strings.Join(args, ", "), strings.Join(strings.Fields(t.Description), " "))
}

// objectKeys lists a JSON object's keys in document order (a Go map would sort them).
func objectKeys(raw json.RawMessage) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			break
		}
	}
	return keys
}

// renderTranscript prints the turns; tool results come before the turn's text (the agent appends
// budget notices after the output they comment on) and carry the tool's name, recovered from the
// tool_use that asked for it.
func renderTranscript(msgs []wire.Message) string {
	names := map[string]string{}
	var lines []string
	for _, m := range msgs {
		label := "Assistant"
		if m.Role == "user" {
			label = "User"
		}
		if m.Content.Blocks == nil {
			if m.Content.Text != "" {
				lines = append(lines, label+": "+m.Content.Text)
			}
			continue
		}
		var results, texts, uses []wire.ContentBlock
		for _, b := range m.Content.Blocks {
			switch {
			case b.Type == "text" && b.Text != "":
				texts = append(texts, b)
			case b.Type == "tool_use":
				uses = append(uses, b)
			case b.Type == "tool_result":
				results = append(results, b)
			}
		}
		if len(results) > 0 {
			lines = append(lines, "User: === Tool results ===\n"+renderResults(results, names))
		}
		for _, b := range texts {
			lines = append(lines, label+": "+b.Text)
		}
		if len(uses) > 0 {
			lines = append(lines, "Assistant: "+renderToolCalls(uses, names))
		}
	}
	return strings.Join(lines, "\n\n")
}

func renderResults(results []wire.ContentBlock, names map[string]string) string {
	parts := make([]string, len(results))
	for i, b := range results {
		name := ""
		if n := names[b.ToolUseID]; n != "" {
			name = " " + n
		}
		parts[i] = "[" + b.ToolUseID + name + "]\n" + b.Content
	}
	return strings.Join(parts, "\n\n")
}

// renderToolCalls echoes tool_use blocks in the exact shape toolProtocol asks for, so round N+1
// never shows the model a rendering of its own request that it did not write.
func renderToolCalls(uses []wire.ContentBlock, names map[string]string) string {
	type call struct {
		ID   string         `json:"id"`
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	}
	// Go sorts the keys of args; TS keeps insertion order. Accepted: only the echoed history differs.
	calls := make([]call, len(uses))
	for i, b := range uses {
		names[b.ID] = b.Name
		calls[i] = call{b.ID, b.Name, b.Input}
		if b.Input == nil {
			calls[i].Args = map[string]any{}
		}
	}
	return string(mustMarshal(map[string]any{"tool_calls": calls}))
}

// ToAgentBuilderPrompt flattens the whole request into the single input_value string the Langflow
// envelope allows: system prompt, then (only when tools are offered) the protocol and the tool
// catalogue, then the transcript.
func ToAgentBuilderPrompt(system string, msgs []wire.Message, tools []wire.ToolDefinition) string {
	parts := []string{strings.TrimSpace(system)}
	if len(tools) > 0 {
		sigs := make([]string, len(tools))
		for i, t := range tools {
			sigs[i] = toolSignature(t)
		}
		parts = append(parts, "=== Tool protocol ===\n"+toolProtocol, "=== Available tools ===\n"+strings.Join(sigs, "\n"))
	}
	parts = append(parts, "--- Conversation ---\n"+renderTranscript(msgs))
	return strings.Join(parts, "\n\n")
}

func post(ctx context.Context, hc *http.Client, runURL, apiKey, input, traceID string) (string, error) {
	body := map[string]string{"input_type": "chat", "output_type": "chat", "input_value": input}
	if traceID != "" { // the agent's Slack threadId: joins Langflow's logs to ours and the thread
		body["session_id"] = traceID
	}
	data, err := wire.PostJSON(ctx, hc, abLabel, runURL, map[string]string{"x-api-key": apiKey}, body)
	if err != nil {
		return "", err
	}
	var env any
	if err := json.Unmarshal(data, &env); err != nil {
		return "", fmt.Errorf("%s: unreadable response", abLabel)
	}
	return ExtractText(env)
}

// AgentBuilderCall sends one round to the flow at runURL (the full run endpoint) with the key as
// x-api-key; a non-empty traceID goes out as session_id on both rounds. An unparseable tool request gets one correction round; if that fails too the
// wreckage is returned as the answer (visible in Slack) rather than an error, which would retry
// the SQS message into the DLQ and lose the investigation silently. No usage: the envelope has
// no token counts.
func AgentBuilderCall(ctx context.Context, hc *http.Client, runURL, apiKey, traceID, system string, msgs []wire.Message, tools []wire.ToolDefinition) (wire.Response, error) {
	prompt := ToAgentBuilderPrompt(system, msgs, tools)
	first, err := post(ctx, hc, runURL, apiKey, prompt, traceID)
	if err != nil {
		return wire.Response{}, err
	}
	if r, ok := ParseReply(first); ok {
		return r, nil
	}
	slog.Warn("Agent builder sent an unparseable tool request — spending the one correction")
	second, err := post(ctx, hc, runURL, apiKey, prompt+"\n\nAssistant: "+first+"\n\nUser: "+correction, traceID)
	if err != nil {
		return wire.Response{}, err
	}
	if r, ok := ParseReply(second); ok {
		return r, nil
	}
	slog.Error("Agent builder tool request still unparseable after the correction — returning it as the answer")
	return wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: second}}, StopReason: "end_turn"}, nil
}
