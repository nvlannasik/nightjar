package api

import (
	"context"
	"net/http"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

// openCountTTL is how long the rail badge's count is reused: every page asks for it.
const openCountTTL = 60 * time.Second

type openCount struct {
	n      int
	capped bool
}

// ListIncidents answers one page of the incident list.
func (h *handlers) ListIncidents(ctx context.Context, req gen.ListIncidentsRequestObject) (gen.ListIncidentsResponseObject, error) {
	f, err := incidentFilter(req.Params)
	if err != nil {
		return nil, err
	}
	pg, err := h.d.Incidents.List(ctx, f)
	if err != nil {
		return nil, h.unavailable(ctx, "list incidents", err)
	}
	items := make([]gen.IncidentRow, 0, len(pg.Rows))
	for _, r := range pg.Rows {
		items = append(items, gen.IncidentRow{Id: r.ID, Alertname: r.Alertname, Namespace: r.Namespace, Cluster: r.Cluster,
			Severity: r.Severity, RootCause: r.RootCause, CreatedAt: r.CreatedAt, ResolvedAt: r.ResolvedAt})
	}
	clusters := h.d.Clusters
	if clusters == nil {
		clusters = []string{}
	}
	return gen.ListIncidents200JSONResponse{Items: items, Total: pg.Total, Capped: pg.Capped, HasMore: pg.HasMore, Clusters: clusters}, nil
}

// CountOpen answers the rail badge's count, cached.
func (h *handlers) CountOpenIncidents(ctx context.Context, _ gen.CountOpenIncidentsRequestObject) (gen.CountOpenIncidentsResponseObject, error) {
	c, err := h.openCache.get(ctx, struct{}{}, func(ctx context.Context) (openCount, error) {
		n, capped, err := h.d.Incidents.CountOpen(ctx)
		return openCount{n, capped}, err
	})
	if err != nil {
		return nil, h.unavailable(ctx, "count open incidents", err)
	}
	return gen.CountOpenIncidents200JSONResponse{Count: c.n, Capped: c.capped}, nil
}

var errNotImplemented = &apiError{http.StatusNotImplemented, "not_implemented", "not built yet", 0}

// The rest of the 4b contract answers 501 until its tasks replace these.
func (h *handlers) GetOverview(context.Context, gen.GetOverviewRequestObject) (gen.GetOverviewResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetIncident(context.Context, gen.GetIncidentRequestObject) (gen.GetIncidentResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetIncidentHarness(context.Context, gen.GetIncidentHarnessRequestObject) (gen.GetIncidentHarnessResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetPostmortem(context.Context, gen.GetPostmortemRequestObject) (gen.GetPostmortemResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListPostmortems(context.Context, gen.ListPostmortemsRequestObject) (gen.ListPostmortemsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListDigests(context.Context, gen.ListDigestsRequestObject) (gen.ListDigestsResponseObject, error) {
	return nil, errNotImplemented
}

var _ IncidentReader = (*incidents.Store)(nil)
