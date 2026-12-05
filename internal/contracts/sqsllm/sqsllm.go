// Package sqsllm is the agent <-> llm-worker SQS contract (devops-ai-agent-worker/src/types.ts).
// Content blocks are Anthropic-shaped on the wire; translating them for other providers is the
// worker's job, never this package's.
package sqsllm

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
	Text      string         `json:"text,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	Content   string         `json:"content,omitempty"`
}

// MarshalJSON keeps the field order and always writes `input` on a tool_use block (as {} when
// nil): the agent replays it to Claude, where tool_use.input is required.
func (b ContentBlock) MarshalJSON() ([]byte, error) {
	w := struct {
		Type      string          `json:"type"`
		Text      string          `json:"text,omitempty"`
		ID        string          `json:"id,omitempty"`
		Name      string          `json:"name,omitempty"`
		Input     *map[string]any `json:"input,omitempty"` // pointer: a non-nil pointer to {} is still written
		ToolUseID string          `json:"tool_use_id,omitempty"`
		Content   string          `json:"content,omitempty"`
	}{b.Type, b.Text, b.ID, b.Name, nil, b.ToolUseID, b.Content}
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

// LLMResponse is the model's answer; StopReason is end_turn, tool_use or max_tokens.
type LLMResponse struct {
	Content    []ContentBlock `json:"content"`
	StopReason string         `json:"stopReason"`
	Usage      *TokenUsage    `json:"usage,omitempty"`
}

// Request is one message on the LLM request queue. TraceID is the agent's Slack threadId,
// logging only and optional.
type Request struct {
	RequestID    string           `json:"requestId"`
	Messages     []Message        `json:"messages"`
	Tools        []ToolDefinition `json:"tools"`
	SystemPrompt string           `json:"systemPrompt"`
	TraceID      string           `json:"traceId,omitempty"`
}

// Response is one message on the shared response queue, routed by RequestID.
type Response struct {
	RequestID string       `json:"requestId"`
	Response  *LLMResponse `json:"response,omitempty"`
	Error     string       `json:"error,omitempty"`
}
