package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/redact"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// inventoryWait is TS's 10 s for one inventory read; the route's 11 s budget is that plus the hop. A var so a
// test can shorten it.
var inventoryWait = 10 * time.Second

var errNoCluster = &apiError{http.StatusNotFound, "not_found", "no such cluster", 0}

// maxReasonUnits is how much of a reason is shown, in UTF-16 units (jsstr.Cut16), as TS cut it.
const maxReasonUnits = 300

// clusters are the registry's clusters, or the one named local (E3).
func (h *handlers) clusters() []gen.ClusterRef {
	c := h.d.HostClusters
	if len(c.Names) == 0 {
		return []gen.ClusterRef{{Name: hosts.LocalName, Local: true}}
	}
	out := make([]gen.ClusterRef, len(c.Names))
	for i, n := range c.Names {
		out[i] = gen.ClusterRef{Name: n, Local: n == c.Local}
	}
	return out
}

// cluster is name when it is one of them: anything else is a 404 before a read.
func (h *handlers) cluster(name string) error {
	if !hostID.MatchString(name) || !slices.ContainsFunc(h.clusters(), func(c gen.ClusterRef) bool { return c.Name == name }) {
		return errNoCluster
	}
	return nil
}

func (h *handlers) ListClusters(context.Context, gen.ListClustersRequestObject) (gen.ListClustersResponseObject, error) {
	return gen.ListClusters200JSONResponse{Items: h.clusters()}, nil
}

// unreachable is a 503 with the reason: URLs redacted first (a transport error names the one it called, and
// a cut inside its user info would keep part of it), then cut to length.
func unreachable(msg string) error {
	return &apiError{http.StatusServiceUnavailable, "cluster_unreachable", jsstr.Cut16(strings.ReplaceAll(redact.URLs(msg), "\n", " "), maxReasonUnits), 0}
}

// readInventory is TS clusterInventory: the tool's answer, or the reason there is none.
func (h *handlers) readInventory(ctx context.Context, name string) (gen.Inventory, error) {
	if h.d.Hosts == nil {
		return gen.Inventory{}, unreachable("MCP is not connected")
	}
	fail := func(cause string) (gen.Inventory, error) { // one warning with the cause, redacted like what the page shows
		h.d.Log.WarnContext(ctx, "api: inventory not read", "cluster", name, "cause", jsstr.Cut16(redact.URLs(cause), maxReasonUnits))
		return gen.Inventory{}, unreachable(cause)
	}
	raw, err := safe.Within(ctx, inventoryWait, func(ctx context.Context) (string, error) {
		return h.d.Hosts.Tool(ctx, name, "k8s_cluster_inventory", map[string]any{"detail": true})
	})
	switch {
	case errors.Is(err, safe.ErrTimeout):
		return fail(name + " did not answer within " + inventoryWait.String())
	case err != nil:
		h.d.Log.WarnContext(ctx, "api: read inventory", "cluster", name, "err", err)
		return gen.Inventory{}, unreachable("Inventory failed: " + err.Error())
	}
	inv, err := parseInventory(raw)
	if err != nil { // a tool failure is text ("Error: …"), not a Go error: show that text
		if strings.TrimSpace(raw) == "" {
			return fail("Empty inventory response")
		}
		return fail(raw)
	}
	return inv, nil
}

// GetClusterInventory answers what a cluster runs, kept a minute per cluster; a failure is never kept.
func (h *handlers) GetClusterInventory(ctx context.Context, req gen.GetClusterInventoryRequestObject) (gen.GetClusterInventoryResponseObject, error) {
	if err := h.cluster(req.Name); err != nil {
		return nil, err
	}
	inv, err := h.invCache.get(ctx, req.Name, func(ctx context.Context) (gen.Inventory, error) { return h.readInventory(ctx, req.Name) })
	var ae *apiError
	switch {
	case errors.As(err, &ae):
		return nil, ae
	case err != nil: // this request's own time ran out while it waited for another's read
		return nil, unreachable(req.Name + " did not answer in time")
	}
	return gen.GetClusterInventory200JSONResponse(inv), nil
}

// GetClusterModel answers the agent's own onboarding model of the whole cluster, from the cache the Slack
// tour uses. It never waits: null while the first build runs (the call starts it). There is no namespace
// parameter: a name nothing checks would start an inventory read and keep a model for each one invented, and
// the page scopes the whole model to a namespace itself.
func (h *handlers) GetClusterModel(ctx context.Context, req gen.GetClusterModelRequestObject) (gen.GetClusterModelResponseObject, error) {
	if err := h.cluster(req.Name); err != nil {
		return nil, err
	}
	key := req.Name
	if len(h.d.HostClusters.Names) == 0 {
		key = "" // the tour keys a single-cluster agent's models by ""
	}
	out := gen.GetClusterModel200JSONResponse{}
	if h.d.Model != nil {
		out.Model = modelView(h.d.Model(ctx, key, ""))
	}
	return out, nil
}
