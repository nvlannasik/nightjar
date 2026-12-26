package api

import (
	"context"
	"net/http"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
)

var errNoPostmortem = &apiError{http.StatusNotFound, "not_found", "no postmortem for this incident", 0}

// ListPostmortems answers the newest draft of every incident that has one.
func (h *handlers) ListPostmortems(ctx context.Context, _ gen.ListPostmortemsRequestObject) (gen.ListPostmortemsResponseObject, error) {
	list, err := h.d.Postmortems.List(ctx)
	if err != nil {
		return nil, h.unavailable(ctx, "list postmortems", err)
	}
	ids := make([]string, 0, len(list))
	for _, m := range list {
		if m.RequestedBy != nil {
			ids = append(ids, *m.RequestedBy)
		}
	}
	names := h.d.Names.Names(ctx, ids)
	items := make([]gen.PostmortemSummary, 0, len(list))
	for _, m := range list {
		items = append(items, gen.PostmortemSummary{IncidentId: m.IncidentID, Alertname: m.Alertname, Headline: m.Headline, Namespace: m.Namespace, Severity: m.Severity,
			CreatedAt: m.CreatedAt, RequestedBy: person(m.RequestedBy, names), Backend: m.Backend, Revisions: m.Revisions})
	}
	return gen.ListPostmortems200JSONResponse{Items: items}, nil
}

// GetPostmortem answers an incident's latest draft. No draft and no such incident are the same 404: the page
// says "no postmortem yet" either way, and a draft cannot exist without its incident.
func (h *handlers) GetPostmortem(ctx context.Context, req gen.GetPostmortemRequestObject) (gen.GetPostmortemResponseObject, error) {
	d, err := h.d.Postmortems.Latest(ctx, req.Id)
	if err != nil {
		return nil, h.unavailable(ctx, "read postmortem", err)
	}
	if d == nil {
		return nil, errNoPostmortem
	}
	// Latest keeps the ISO string the TS agent wrote; the contract's date-time is parsed from it here.
	at, err := time.Parse(time.RFC3339, d.CreatedAt)
	if err != nil {
		return nil, h.unavailable(ctx, "read postmortem", err)
	}
	var ids []string
	if d.RequestedBy != nil {
		ids = []string{*d.RequestedBy}
	}
	return gen.GetPostmortem200JSONResponse{IncidentId: req.Id, CreatedAt: at, RequestedBy: person(d.RequestedBy, h.d.Names.Names(ctx, ids)),
		Backend: d.Backend, Markdown: d.Markdown}, nil
}

// ListDigests answers the daily digests that were posted, newest day first.
func (h *handlers) ListDigests(ctx context.Context, _ gen.ListDigestsRequestObject) (gen.ListDigestsResponseObject, error) {
	posted, err := h.d.Digests.Archive(ctx)
	if err != nil {
		return nil, h.unavailable(ctx, "list digests", err)
	}
	items := make([]gen.Digest, 0, len(posted))
	for _, p := range posted {
		items = append(items, gen.Digest{Day: p.Day, Text: p.Text, PostedAt: p.PostedAt})
	}
	return gen.ListDigests200JSONResponse{Items: items}, nil
}
