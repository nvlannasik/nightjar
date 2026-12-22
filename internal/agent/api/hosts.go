package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

const (
	// hostsTTL: the three hosts operations are views of one model, read at most this often (E1). Each read is
	// 4 + N MCP calls per cluster.
	hostsTTL = 15 * time.Second
	// hostsBudget is TS's 25 s for the whole read, and what a hosts request may take (E2).
	hostsBudget = 26 * time.Second
	// hostsClusterBudget is how long one cluster may take before it is shown as unreachable.
	hostsClusterBudget = 12 * time.Second
	// historyHours is the week the host page draws.
	historyHours = 168
)

// hostID is a cluster, node or host name as it may appear in a URL (TS HOST_ID); anything else is a 404
// before a read.
var hostID = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

var errNotFound = &apiError{http.StatusNotFound, "not_found", "no such cluster or host", 0}

// model is the hosts model of the last 15 s, read once however many requests ask.
func (h *handlers) model(ctx context.Context) (hosts.Model, error) {
	if h.d.Hosts == nil {
		return hosts.Model{}, h.unavailable(ctx, "read hosts", errors.New("no hosts source"))
	}
	m, err := h.hostsCache.get(ctx, struct{}{}, func(ctx context.Context) (hosts.Model, error) {
		return hosts.Build(hosts.Load(ctx, h.d.Hosts, h.d.HostClusters, hostsClusterBudget)), nil
	})
	if err != nil {
		return m, h.unavailable(ctx, "read hosts", err)
	}
	return m, nil
}

// ListHosts answers every host, grouped by cluster.
func (h *handlers) ListHosts(ctx context.Context, _ gen.ListHostsRequestObject) (gen.ListHostsResponseObject, error) {
	m, err := h.model(ctx)
	if err != nil {
		return nil, err
	}
	f := gen.Fleet{Clusters: groups(m.Clusters), Standalone: cards(m.Standalone), Actions: actions(m.Actions), Unavailable: m.Unavailable}
	s := m.Summary
	f.Summary = gen.FleetSummary{Hosts: s.Hosts, Clusters: s.Clusters, Standalone: s.Standalone, Reporting: s.Reporting, NeedLook: s.NeedLook, Unreachable: s.Unreachable}
	return gen.ListHosts200JSONResponse(f), nil
}

// ListClusterHosts answers one cluster's group and the actions on its hosts.
func (h *handlers) ListClusterHosts(ctx context.Context, req gen.ListClusterHostsRequestObject) (gen.ListClusterHostsResponseObject, error) {
	if !hostID.MatchString(req.Name) {
		return nil, errNotFound
	}
	m, err := h.model(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(m.Clusters, func(g hosts.Group) bool { return g.Name == req.Name })
	if i < 0 {
		return nil, errNotFound
	}
	g := m.Clusters[i]
	ids := map[string]bool{}
	for _, c := range g.Cards {
		ids[c.ID] = true
	}
	mine := []vm.VMActionRow{}
	for _, a := range m.Actions {
		if ids[a.Host] {
			mine = append(mine, a)
		}
	}
	return gen.ListClusterHosts200JSONResponse{Group: group(g), Actions: actions(mine), Unavailable: m.Unavailable}, nil
}

// GetHost answers one host by its id, or by its name when it is standalone, with its week of history. The
// history is not in the model (it is per host and large): it is read for this request, and a history that
// cannot be read is null and said so.
func (h *handlers) GetHost(ctx context.Context, req gen.GetHostRequestObject) (gen.GetHostResponseObject, error) {
	if !hostID.MatchString(req.Id) {
		return nil, errNotFound
	}
	m, err := h.model(ctx)
	if err != nil {
		return nil, err
	}
	c, ok := findCard(m, req.Id)
	if !ok {
		return nil, errNotFound
	}
	out := gen.GetHost200JSONResponse{Host: card(c), Unavailable: append([]string{}, m.Unavailable...), Actions: []gen.HostAction{}}
	for _, a := range m.Actions {
		if a.Host == c.ID {
			out.Actions = append(out.Actions, action(a))
		}
	}
	points, err := h.d.Hosts.History(ctx, c.ID, historyHours)
	if err != nil {
		h.d.Log.WarnContext(ctx, "api: read host history", "host", c.ID, "err", err)
		out.Unavailable = append(out.Unavailable, "history: could not be read")
		return out, nil
	}
	w := history(hosts.Week(points, h.d.Now()))
	out.History = &w
	return out, nil
}

// findCard is TS hostPage's lookup: the card with this id, or a standalone host with this name.
func findCard(m hosts.Model, id string) (hosts.Card, bool) {
	for _, g := range m.Clusters {
		for _, c := range g.Cards {
			if c.ID == id || (c.Cluster == nil && c.Name == id) {
				return c, true
			}
		}
	}
	for _, c := range m.Standalone {
		if c.ID == id || (c.Cluster == nil && c.Name == id) {
			return c, true
		}
	}
	return hosts.Card{}, false
}
