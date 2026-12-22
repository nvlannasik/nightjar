package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// inventoryWait is TS's 10 s for one inventory read; the route's 11 s budget is that plus the hop. A var so a
// test can shorten it.
var inventoryWait = 10 * time.Second

var (
	errNoCluster   = &apiError{http.StatusNotFound, "not_found", "no such cluster", 0}
	errBadNS       = &apiError{http.StatusUnprocessableEntity, "invalid_namespace", "ns is not a namespace name", 0}
	namespaceName  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`) // a DNS label, as Kubernetes
	maxReasonRunes = 300
)

type clusterRef struct {
	Name  string `json:"name"`
	Local bool   `json:"local"`
}

// clusters are the registry's clusters, or the one named local (E3).
func (h *handlers) clusters() []clusterRef {
	c := h.d.HostClusters
	if len(c.Names) == 0 {
		return []clusterRef{{hosts.LocalName, true}}
	}
	out := make([]clusterRef, len(c.Names))
	for i, n := range c.Names {
		out[i] = clusterRef{n, n == c.Local}
	}
	return out
}

// cluster is name when it is one of them: anything else is a 404 before a read.
func (h *handlers) cluster(name string) error {
	if !hostID.MatchString(name) || !slices.ContainsFunc(h.clusters(), func(c clusterRef) bool { return c.Name == name }) {
		return errNoCluster
	}
	return nil
}

func (h *handlers) ListClusters(context.Context, gen.ListClustersRequestObject) (gen.ListClustersResponseObject, error) {
	return body{struct {
		Items []clusterRef `json:"items"`
	}{h.clusters()}}, nil
}

func unreachable(msg string) error {
	return &apiError{http.StatusServiceUnavailable, "cluster_unreachable", jsstr.Cut16(strings.ReplaceAll(msg, "\n", " "), maxReasonRunes), 0}
}

// readInventory is TS clusterInventory: the tool's answer, or the reason there is none.
func (h *handlers) readInventory(ctx context.Context, name string) (inventory, error) {
	if h.d.Hosts == nil {
		return inventory{}, unreachable("MCP is not connected")
	}
	raw, err := safe.Within(ctx, inventoryWait, func(ctx context.Context) (string, error) {
		return h.d.Hosts.Tool(ctx, name, "k8s_cluster_inventory", map[string]any{"detail": true})
	})
	switch {
	case errors.Is(err, safe.ErrTimeout):
		return inventory{}, unreachable(name + " did not answer within " + inventoryWait.String())
	case err != nil:
		return inventory{}, unreachable("Inventory failed: " + err.Error())
	}
	inv, err := parseInventory(raw)
	if err != nil { // a tool failure is text ("Error: …"), not a Go error: show that text
		if strings.TrimSpace(raw) == "" {
			return inventory{}, unreachable("Empty inventory response")
		}
		return inventory{}, unreachable(raw)
	}
	return inv, nil
}

// GetClusterInventory answers what a cluster runs, kept a minute per cluster; a failure is never kept.
func (h *handlers) GetClusterInventory(ctx context.Context, req gen.GetClusterInventoryRequestObject) (gen.GetClusterInventoryResponseObject, error) {
	if err := h.cluster(req.Name); err != nil {
		return nil, err
	}
	inv, err := h.invCache.get(ctx, req.Name, func(ctx context.Context) (inventory, error) { return h.readInventory(ctx, req.Name) })
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, h.unavailable(ctx, "read inventory", err)
	}
	return body{inv}, nil
}

// GetClusterModel answers the agent's own onboarding model, from the cache the Slack tour uses. It never
// waits: null while the first build runs (the call starts it).
func (h *handlers) GetClusterModel(ctx context.Context, req gen.GetClusterModelRequestObject) (gen.GetClusterModelResponseObject, error) {
	if err := h.cluster(req.Name); err != nil {
		return nil, err
	}
	ns := ""
	if req.Params.Ns != nil {
		ns = *req.Params.Ns
	}
	if ns != "" && !namespaceName.MatchString(ns) {
		return nil, errBadNS
	}
	key := req.Name
	if len(h.d.HostClusters.Names) == 0 {
		key = "" // the tour keys a single-cluster agent's models by ""
	}
	out := struct {
		Model *modelOut `json:"model"`
	}{}
	if h.d.Model != nil {
		out.Model = modelView(h.d.Model(ctx, key, ns))
	}
	return body{out}, nil
}
