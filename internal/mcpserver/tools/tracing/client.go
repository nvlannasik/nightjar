// Package tracing ports devops-mcp-server/src/tools/tracing (Tempo and Jaeger backends).
package tracing

import (
	"fmt"
	"net/http"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// adapterFor picks the backend at call time, so a missing TRACING_URL is that tool's refusal and
// not a startup failure (client.ts getAdapter).
func adapterFor(cfg mcpserver.Config, hc *http.Client) (adapter, error) {
	if cfg.Tracing.URL == "" {
		return nil, &mcpserver.ValidationError{Msg: "Tracing not configured — set TRACING_URL (and TRACING_BACKEND=tempo|jaeger)"}
	}
	h := mcpserver.NewHTTPClient(hc, cfg.Tracing, cfg.UpstreamTimeout)
	switch cfg.TracingBackend {
	case "tempo":
		return tempo{h}, nil
	case "jaeger":
		return jaeger{h}, nil
	}
	return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("Unknown TRACING_BACKEND %q — use tempo or jaeger", cfg.TracingBackend)}
}
