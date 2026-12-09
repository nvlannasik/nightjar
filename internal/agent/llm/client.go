package llm

import (
	"context"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// Response is what the agent's loop gets back: the model's answer plus who gave it. A single
// provider leaves the attribution empty; the router fills it. Descended is non-empty only when a
// heavy chain went on to the light lane (why, in words).
type Response struct {
	wire.Response
	Backend, Route, Model, Descended string
}

// Client is the one call every investigation's LLM request goes through.
type Client interface {
	Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (Response, error)
}
