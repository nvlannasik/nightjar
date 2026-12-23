package api

import (
	"context"
	"errors"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/redact"
	"github.com/nvlannasik/nightjar/internal/agent/topology"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// clustersTTL keeps a tool list and an inventory.
const clustersTTL = time.Minute

// toolsWait bounds listing tools. Neither client's ListTools makes a round trip (they return the list found
// at connect), so this is a guard for a client that one day does. A var so a test can shorten it.
var toolsWait = 5 * time.Second

// toolList is the local server's tools, kept a minute. A failure is never kept.
func (h *handlers) toolList(ctx context.Context) ([]wire.ToolDefinition, error) {
	return h.toolsCache.get(ctx, struct{}{}, func(ctx context.Context) ([]wire.ToolDefinition, error) {
		if h.d.LocalTools == nil {
			return nil, errors.New("MCP is not connected")
		}
		return safe.Within(ctx, toolsWait, h.d.LocalTools)
	})
}

// GetTopology answers what the agent is wired to. A tool list that cannot be read is no capabilities and a
// reason in tools_error: the page still answers. That happens when MCP is not connected yet, when the
// cluster router refuses the local cluster (it is not in the registry), or when the read passes toolsWait.
func (h *handlers) GetTopology(ctx context.Context, _ gen.GetTopologyRequestObject) (gen.GetTopologyResponseObject, error) {
	tools, err := h.toolList(ctx)
	t := topology.Build(h.d.Config, h.d.Routes, h.d.RoutesErr, tools)
	if err != nil {
		t.ToolsError = h.toolsError(ctx, err)
	}
	return gen.GetTopology200JSONResponse(t), nil
}

// toolsError is the sentence for a tool list that could not be read, with the URLs a transport error names
// (they may carry a token) redacted.
func (h *handlers) toolsError(ctx context.Context, err error) *string {
	h.d.Log.WarnContext(ctx, "api: read the tool list", "err", err)
	msg := "the tool list could not be read: " + err.Error()
	if errors.Is(err, safe.ErrTimeout) {
		msg = "the tool list did not answer in time"
	}
	msg = redact.URLs(msg)
	return &msg
}
