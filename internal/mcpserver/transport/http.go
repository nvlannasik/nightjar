package transport

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/middleware"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// HTTPHandler serves POST /mcp (stateless, a fresh MCP server per request, as the TS server does)
// and GET /health. /mcp sits behind BearerAuth only when cfg.AuthToken is set.
func HTTPHandler(reg *mcpserver.Registry, cfg mcpserver.Config) http.Handler {
	timeout := cfg.HandlerTimeout()
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return newServer(reg, timeout, logger.CorrelationID(r.Context()))
	}, &mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})

	log := logger.FromContext(context.Background())
	var mcpH http.Handler = h
	if cfg.AuthToken != "" {
		mcpH = middleware.BearerAuth(cfg.AuthToken)(h)
		log.Info("MCP HTTP auth enabled (bearer token required on /mcp)")
	} else {
		log.Warn("MCP HTTP running WITHOUT auth — set MCP_AUTH_TOKEN to require a bearer token")
	}

	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpH)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "tools": len(reg.List())})
	})
	// The span is outermost so the request id, the access log and tool logs all see it.
	return telemetry.HTTPHandler(middleware.RequestID(middleware.Logging(middleware.Recover(mux))), "mcp")
}
