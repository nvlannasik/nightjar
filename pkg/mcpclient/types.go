// Package mcpclient is the agent's MCP client: its own mcp-server and a remote cluster's.
package mcpclient

import (
	"context"

	"github.com/nvlannasik/nightjar/pkg/llm"
)

// Tools is what the agent loop and the cluster router need from an MCP backend (TS McpTools).
type Tools interface {
	Connect(ctx context.Context) error
	Close() error
	// ListTools returns the list discovered at the last connect, with no round trip: the loop
	// asks every turn. ctx exists so a router can pick a cluster from it; HTTPClient ignores it.
	ListTools(ctx context.Context) ([]llm.ToolDefinition, error)
	// CallTool returns the tool's text. A tool-side failure (isError) is that text, not an error.
	CallTool(ctx context.Context, name string, args map[string]any) (string, error)
	Ping(ctx context.Context) error
}
