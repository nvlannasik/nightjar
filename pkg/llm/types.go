// Package llm is the one home of the Anthropic-shaped LLM message types (the agent <-> llm-worker
// wire format), the translation to OpenAI chat, and the OpenAI-compatible and Anthropic HTTP
// clients. Translating blocks for another provider happens here, never by stringifying a block.
package llm

import (
	"bytes"
	"encoding/json"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// ToolDefinition is one tool offered to the model; the schema is kept verbatim.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ContentBlock is a text, tool_use or tool_result block; unused fields are absent on the wire.
type ContentBlock struct {
	Type      string         `json:"type"`
	Thinking  string         `json:"thinking,omitempty"`  // Claude thinking block; must ride back whole with Signature
	Signature string         `json:"signature,omitempty"` // Claude thinking block signature
	Data      string         `json:"data,omitempty"`      // redacted_thinking payload
	Text      string         `json:"text,omitempty"`
	Reasoning string         `json:"reasoning,omitempty"` // a thinking model's reasoning, echoed back verbatim (DeepSeek 400s without it)
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	Content   string         `json:"content,omitempty"`
}

// MarshalJSON keeps the field order and always writes `input` on a tool_use block (as {} when
// nil) and `thinking`+`signature` on a thinking block (even when empty): the agent replays them
// to Claude, where those fields are required.
func (b ContentBlock) MarshalJSON() ([]byte, error) {
	w := struct {
		Type      string          `json:"type"`
		Thinking  *string         `json:"thinking,omitempty"` // pointer: a non-nil "" is still written
		Signature *string         `json:"signature,omitempty"`
		Data      string          `json:"data,omitempty"`
		Text      *string         `json:"text,omitempty"` // pointer: a text block keeps "text":"" (TS does)
		Reasoning string          `json:"reasoning,omitempty"`
		ID        string          `json:"id,omitempty"`
		Name      string          `json:"name,omitempty"`
		Input     *map[string]any `json:"input,omitempty"` // pointer: a non-nil pointer to {} is still written
		ToolUseID string          `json:"tool_use_id,omitempty"`
		Content   string          `json:"content,omitempty"`
	}{Type: b.Type, Data: b.Data, Reasoning: b.Reasoning, ID: b.ID, Name: b.Name, ToolUseID: b.ToolUseID, Content: b.Content}
	if b.Type == "text" || b.Text != "" {
		w.Text = &b.Text
	}
	if b.Type == "thinking" || b.Thinking != "" || b.Signature != "" {
		w.Thinking, w.Signature = &b.Thinking, &b.Signature
	}
	switch {
	case b.Type == "tool_use" && b.Input == nil:
		w.Input = &map[string]any{}
	case len(b.Input) > 0 || b.Type == "tool_use":
		w.Input = &b.Input
	}
	return response.Marshal(w)
}

// Content is a message body: a plain string, or blocks (TypeScript's string | ContentBlock[]).
type Content struct {
	Text   string
	Blocks []ContentBlock // non-nil (even empty) means the wire value is an array
}

// MarshalJSON writes the array form when Blocks is set, else the string.
func (c Content) MarshalJSON() ([]byte, error) {
	if c.Blocks != nil {
		return response.Marshal(c.Blocks)
	}
	return response.Marshal(c.Text)
}

// UnmarshalJSON accepts a string or an array of blocks.
func (c *Content) UnmarshalJSON(b []byte) error {
	*c = Content{}
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("[")) {
		c.Blocks = []ContentBlock{}
		return json.Unmarshal(b, &c.Blocks)
	}
	return json.Unmarshal(b, &c.Text)
}

// SystemNotePrefix starts an assistant message the code around the model wrote (a remediation's outcome), not
// the model. The agent writes it and the dashboard recognises it by it.
const SystemNotePrefix = "[system note] "

// Message is one turn; Role is "user" or "assistant".
type Message struct {
	Role    string  `json:"role"`
	Content Content `json:"content"`
}

// TokenUsage is what the model reported.
type TokenUsage struct {
	InputTokens         int `json:"inputTokens"`
	OutputTokens        int `json:"outputTokens"`
	CacheReadTokens     int `json:"cacheReadTokens"`
	CacheCreationTokens int `json:"cacheCreationTokens"`
}

// Response is the model's answer; StopReason is end_turn, tool_use or max_tokens.
type Response struct {
	Content    []ContentBlock `json:"content"`
	StopReason string         `json:"stopReason"`
	Usage      *TokenUsage    `json:"usage,omitempty"`
}
