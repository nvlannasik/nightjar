// Package sqsllm is the agent <-> llm-worker SQS contract (devops-ai-agent-worker/src/types.ts).
// Content blocks are Anthropic-shaped on the wire; translating them for other providers is the
// worker's job, never this package's.
package sqsllm

import (
	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// The message types live in pkg/llm; these aliases keep the contract's names.
type (
	ToolDefinition = llm.ToolDefinition
	ContentBlock   = llm.ContentBlock
	Content        = llm.Content
	Message        = llm.Message
	TokenUsage     = llm.TokenUsage
	LLMResponse    = llm.Response
)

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

// Encode is the one way to serialise a reply: response.Marshal keeps <, > and & verbatim, as
// JSON.stringify does (encoding/json would escape them).
func (r Response) Encode() ([]byte, error) { return response.Marshal(r) }
