// Package backend holds the agent's per-vendor LLM clients over pkg/llm. The router holds several.
package backend

import (
	"context"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// Backend is one model endpoint. MaxTokens is this backend's own output ceiling: a reasoning model
// spends it thinking, so one global number cannot fit a fast model and a reasoning one.
type Backend interface {
	Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (wire.Response, error)
	MaxTokens() int
	Model() string
}
