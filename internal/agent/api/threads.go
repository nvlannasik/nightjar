package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
)

// valkeyWait is how long the conversation store may take inside a request's 10 s. A var so a test can shorten it.
var valkeyWait = 3 * time.Second

// maxThreads is the most threads one listing holds, the agent's own bound.
const maxThreads = 100

// threadTS is a Slack message timestamp as TS routed it; anything else is a 404 before a read.
var threadTS = regexp.MustCompile(`^\d{1,12}\.\d{1,9}$`)

var errNoConversationStore = errors.New("no conversation store")

var errNoThread = &apiError{http.StatusNotFound, "not_found", "no such thread", 0}

// conversations is the agent's conversation store, or the 503 that says it is not there.
func (h *handlers) conversations(ctx context.Context) (ConversationReader, error) {
	if h.d.Conversations == nil {
		return nil, h.unavailable(ctx, "read conversations", errNoConversationStore)
	}
	return h.d.Conversations, nil
}

// threadIncident is the incident row's half of a thread, nil when the thread has none.
func threadIncident(t incidents.ThreadIncident) *gen.ThreadIncident {
	return &gen.ThreadIncident{Id: t.ID, Alertname: t.Alertname, Headline: t.Headline, Severity: t.Severity, Resolved: t.Resolved}
}

func skillsOf(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ListThreads answers the threads that still hold a conversation, newest first, each with the incident it was
// opened for. Valkey's own deadline is inside the request's.
func (h *handlers) ListThreads(ctx context.Context, _ gen.ListThreadsRequestObject) (gen.ListThreadsResponseObject, error) {
	conv, err := h.conversations(ctx)
	if err != nil {
		return nil, err
	}
	vctx, cancel := context.WithTimeout(ctx, valkeyWait)
	defer cancel()
	list, err := conv.List(vctx, maxThreads)
	if err != nil {
		return nil, h.unavailable(ctx, "list conversations", err)
	}
	ids := make([]string, len(list))
	for i, t := range list {
		ids[i] = t.ThreadID
	}
	inc, err := h.d.Incidents.ThreadIncidents(ctx, ids)
	if err != nil {
		return nil, h.unavailable(ctx, "read thread incidents", err)
	}
	items := make([]gen.ThreadSummary, 0, len(list))
	for _, t := range list {
		s := gen.ThreadSummary{ThreadTs: t.ThreadID, Messages: t.Messages, TtlSeconds: t.TTLSeconds, RcaSent: t.RcaSent, Skills: skillsOf(t.Skills)}
		if i, ok := inc[t.ThreadID]; ok {
			s.Incident = threadIncident(i)
		}
		items = append(items, s)
	}
	return gen.ListThreads200JSONResponse{Items: items, InMemory: conv.InProcess()}, nil
}

// GetThread answers one thread's conversation, cut for the wire (see messageOf). A thread that holds none any
// more is held false, and still names its incident.
func (h *handlers) GetThread(ctx context.Context, req gen.GetThreadRequestObject) (gen.GetThreadResponseObject, error) {
	if !threadTS.MatchString(req.Ts) {
		return nil, errNoThread
	}
	conv, err := h.conversations(ctx)
	if err != nil {
		return nil, err
	}
	// Before the messages: a turn that ends between the two reads then shows its answer with answering still true,
	// and never reads as "ended without an answer".
	answering := false
	if asker := h.asker(); asker != nil {
		answering = asker.Answering(req.Ts)
	}
	vctx, cancel := context.WithTimeout(ctx, valkeyWait)
	defer cancel()
	mem, err := conv.Inspect(vctx, req.Ts)
	if err != nil {
		return nil, h.unavailable(ctx, "read conversation", err)
	}
	inc, err := h.d.Incidents.ThreadIncidents(ctx, []string{req.Ts})
	if err != nil {
		return nil, h.unavailable(ctx, "read thread incident", err)
	}
	out := gen.GetThread200JSONResponse{ThreadTs: req.Ts, Skills: []string{}, Messages: []gen.ThreadMessage{}, Answering: answering}
	if i, ok := inc[req.Ts]; ok {
		out.Incident = threadIncident(i)
	}
	if mem == nil {
		return out, nil
	}
	return held(out, mem), nil
}

func held(out gen.GetThread200JSONResponse, mem *memory.ThreadMemory) gen.GetThread200JSONResponse {
	out.Held, out.TtlSeconds, out.RcaSent, out.Skills = true, mem.TTLSeconds, mem.RcaSent, skillsOf(mem.Skills)
	for _, m := range mem.Messages {
		out.Messages = append(out.Messages, messageOf(m))
	}
	return out
}
