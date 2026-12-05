// Package transport serves a Registry over MCP streamable HTTP and stdio, and probes upstreams.
package transport

import (
	"context"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// NewMCPServer registers every tool with the SDK's low-level AddTool and the raw advertised schema
// (never inference from a Go type), so tools/list matches the TypeScript server byte for byte.
func NewMCPServer(reg *mcpserver.Registry, timeout time.Duration) *mcp.Server {
	return newServer(reg, timeout, "")
}

// newServer is NewMCPServer with a correlation id every call carries (HTTP: the request's id;
// stdio: none, so each call gets its own).
func newServer(reg *mcpserver.Registry, timeout time.Duration, corrID string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "devops-mcp-server", Version: "1.0.0"}, nil)
	s.AddReceivingMiddleware(unknownToolAsResult(reg))
	for _, t := range reg.List() {
		s.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: t.AdvertisedSchema}, handler(t, timeout, corrID))
	}
	return s
}

func handler(t mcpserver.Tool, timeout time.Duration, corrID string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if corrID != "" {
			ctx = logger.WithCorrelationID(ctx, corrID)
		}
		var raw json.RawMessage
		if req.Params != nil {
			raw = req.Params.Arguments
		}
		out := mcpserver.Invoke(ctx, t, raw, timeout)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Text}}, IsError: out.IsError}, nil
	}
}

// unknownToolAsResult mirrors the TS SDK: a tools/call for a name the registry does not serve is a
// tool error result, not a JSON-RPC error (the agent's client would throw, reconnect and retry).
func unknownToolAsResult(reg *mcpserver.Registry) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && method == "tools/call" && p != nil {
				if _, found := reg.Find(p.Name); !found {
					return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: "MCP error -32602: Tool " + p.Name + " not found"}},
						IsError: true,
					}, nil
				}
			}
			return next(ctx, method, req)
		}
	}
}
