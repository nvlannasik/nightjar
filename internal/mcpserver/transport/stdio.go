package transport

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// ServeStdio serves the registry on stdin/stdout until ctx ends or the client disconnects.
func ServeStdio(ctx context.Context, reg *mcpserver.Registry, timeout time.Duration) error {
	logger.FromContext(ctx).Info("MCP Server started in stdio mode", "transport", "stdio")
	err := NewMCPServer(reg, timeout).Run(ctx, &mcp.StdioTransport{})
	if ctx.Err() != nil { // SIGTERM is a normal shutdown
		return nil
	}
	return err
}
