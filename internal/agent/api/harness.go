package api

import (
	"context"
	"net/http"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
)

// harnessTTL is how long the harness page's answer is reused: it is the same for every reader and three
// statements back it.
const harnessTTL = 60 * time.Second

var errNoGate = &apiError{http.StatusNotFound, "not_found", "no such gate", 0}

// GetHarness answers how often each gate fired over 30 days and how long the model calls took over 7.
func (h *handlers) GetHarness(ctx context.Context, _ gen.GetHarnessRequestObject) (gen.GetHarnessResponseObject, error) {
	v, err := h.harnessCache.get(ctx, struct{}{}, h.d.Trace.Harness)
	if err != nil {
		return nil, h.unavailable(ctx, "read harness", err)
	}
	out := gen.GetHarness200JSONResponse{Runs7d: v.Runs7, Runs30d: v.Runs30,
		Gates: make([]gen.GateRow, 0, len(v.Gates)), Llm: make([]gen.LlmLatency, 0, len(v.LLM))}
	for _, g := range v.Gates {
		out.Gates = append(out.Gates, gen.GateRow{Name: g.Name, Outcome: g.Outcome, D7: g.D7, D30: g.D30})
	}
	for _, l := range v.LLM {
		out.Llm = append(out.Llm, gen.LlmLatency{Backend: l.Backend, Calls: l.Calls, P50Ms: l.P50, P95Ms: l.P95})
	}
	return out, nil
}

// GetHarnessGate answers one gate's thirty days and newest events. A name outside the closed list is a 404
// before any read: it comes from the URL.
func (h *handlers) GetHarnessGate(ctx context.Context, req gen.GetHarnessGateRequestObject) (gen.GetHarnessGateResponseObject, error) {
	if !trace.IsGate(req.Name) {
		return nil, errNoGate
	}
	g, err := h.d.Trace.Gate(ctx, req.Name)
	if err != nil {
		return nil, h.unavailable(ctx, "read harness gate", err)
	}
	out := gen.GetHarnessGate200JSONResponse{Name: req.Name, Daily: make([]gen.GateDay, 0, len(g.Daily)), Events: make([]gen.GateEvent, 0, len(g.Events))}
	for _, d := range g.Daily {
		out.Daily = append(out.Daily, gen.GateDay{Day: d.Day, Count: d.Count})
	}
	for _, e := range g.Events {
		out.Events = append(out.Events, gen.GateEvent{ThreadTs: e.ThreadTs, Outcome: e.Outcome, Detail: e.Detail, CreatedAt: e.CreatedAt, IncidentId: e.IncidentID})
	}
	return out, nil
}
