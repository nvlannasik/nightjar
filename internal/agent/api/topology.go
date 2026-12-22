package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/topology"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// clustersTTL keeps a tool list and an inventory.
const clustersTTL = time.Minute

// toolsWait bounds listing tools, which goes over the network for a cluster router: well inside the
// request's 10 s. A var so a test can shorten it.
var toolsWait = 5 * time.Second

// body is a 200 whose JSON the handler marshals itself: the generated 200 types of these operations are
// anonymous structs. The tests decode every body strictly into the generated types, so the contract is pinned.
type body struct{ v any }

func (b body) write(w http.ResponseWriter) error {
	out, err := json.Marshal(b.v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(out)
	return err
}

func (b body) VisitGetTopologyResponse(w http.ResponseWriter) error         { return b.write(w) }
func (b body) VisitListClustersResponse(w http.ResponseWriter) error        { return b.write(w) }
func (b body) VisitGetClusterInventoryResponse(w http.ResponseWriter) error { return b.write(w) }
func (b body) VisitGetClusterModelResponse(w http.ResponseWriter) error     { return b.write(w) }

var urlInText = regexp.MustCompile(`https?://[^\s"']+`)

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
// reason in tools_error: the page still answers.
func (h *handlers) GetTopology(ctx context.Context, _ gen.GetTopologyRequestObject) (gen.GetTopologyResponseObject, error) {
	tools, err := h.toolList(ctx)
	t := topology.Build(h.d.Config, h.d.Routes, h.d.RoutesErr, tools)
	if err != nil {
		h.d.Log.WarnContext(ctx, "api: read the tool list", "err", err)
		msg := "the tool list could not be read: " + err.Error()
		if errors.Is(err, safe.ErrTimeout) {
			msg = "the tool list did not answer in time"
		}
		// a transport error may carry the URL it called, which may carry a token
		msg = urlInText.ReplaceAllStringFunc(msg, topology.Redact)
		t.ToolsError = &msg
	}
	return body{t}, nil
}
