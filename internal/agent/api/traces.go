package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
)

const (
	defaultReplayDays = 30
	maxReplayDays     = 90
)

var errTraceTooLarge = &apiError{http.StatusRequestEntityTooLarge, "trace_too_large", "the trace is over 16 MB of payload or 2,000 events, too large to export", 0}

// GetTrace answers one thread's stored events whole: the source a replay reads. The size is judged by the
// database before any payload is read. The feedback is the top-level incident's of the thread; a thread with
// no incident has none, and is still a trace.
func (h *handlers) GetTrace(ctx context.Context, req gen.GetTraceRequestObject) (gen.GetTraceResponseObject, error) {
	if !threadTS.MatchString(req.Ts) {
		return nil, errNoThread
	}
	evs, err := h.d.Trace.Export(ctx, req.Ts)
	if errors.Is(err, trace.ErrTooLarge) {
		return nil, errTraceTooLarge
	}
	if err != nil {
		return nil, h.unavailable(ctx, "export trace", err)
	}
	if len(evs) == 0 {
		return nil, errNoThread
	}
	fb, err := h.feedbackOf(ctx, req.Ts)
	if err != nil {
		return nil, err
	}
	out := gen.GetTrace200JSONResponse{ThreadTs: req.Ts, Events: make([]gen.TraceEvent, 0, len(evs)), Feedback: fb}
	for _, e := range evs {
		// A raw value is written as stored: a number is not re-formatted, a nested key keeps its place.
		payload := make(map[string]any, len(e.Payload))
		for k, v := range e.Payload {
			payload[k] = json.RawMessage(v)
		}
		out.Events = append(out.Events, gen.TraceEvent{ThreadTs: e.ThreadTs, Seq: e.Seq, Kind: e.Kind, Name: e.Name, Outcome: e.Outcome, Payload: payload, CreatedAt: e.CreatedAt})
	}
	h.d.Log.InfoContext(ctx, "api: trace exported", "actor_id", userFromCtx(ctx).ID, "thread_ts", req.Ts, "events", len(evs))
	return out, nil
}

// feedbackOf is what on-call confirmed about the incident the thread was opened for; [] for a thread with none.
func (h *handlers) feedbackOf(ctx context.Context, thread string) ([]gen.TraceFeedback, error) {
	out := []gen.TraceFeedback{}
	inc, err := h.d.Incidents.ThreadIncidents(ctx, []string{thread})
	if err != nil {
		return nil, h.unavailable(ctx, "read thread incident", err)
	}
	i, ok := inc[thread]
	if !ok {
		return out, nil
	}
	rows, err := h.d.Incidents.FeedbackOf(ctx, i.ID)
	if err != nil {
		return nil, h.unavailable(ctx, "read feedback", err)
	}
	for _, f := range rows {
		out = append(out, gen.TraceFeedback{ConfirmedRootCause: f.ConfirmedRootCause, ActionTaken: f.ActionTaken, Outcome: f.Outcome})
	}
	return out, nil
}

// ListReplayCandidates answers the recent incidents whose recorded run is worth a replay case.
func (h *handlers) ListReplayCandidates(ctx context.Context, req gen.ListReplayCandidatesRequestObject) (gen.ListReplayCandidatesResponseObject, error) {
	days := defaultReplayDays
	if p := req.Params.Days; p != nil {
		if *p < 1 || *p > maxReplayDays {
			return nil, errInvalidFilter
		}
		days = *p
	}
	cs, err := h.d.Incidents.ReplayCandidates(ctx, days)
	if err != nil {
		return nil, h.unavailable(ctx, "read replay candidates", err)
	}
	items := make([]gen.ReplayCandidate, 0, len(cs))
	for _, c := range cs {
		gates := c.Gates
		if gates == nil {
			gates = []string{}
		}
		items = append(items, gen.ReplayCandidate{IncidentId: c.IncidentID, ThreadTs: c.ThreadTs, Alertname: c.Alertname, Namespace: c.Namespace,
			CreatedAt: c.CreatedAt, Confirmed: c.Confirmed, Rejected: c.Rejected, NotFixed: c.NotFixed, Gates: gates})
	}
	return gen.ListReplayCandidates200JSONResponse{Days: days, Items: items}, nil
}
