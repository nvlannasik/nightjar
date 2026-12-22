package api

import (
	"context"
	"net/http"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
)

// The rest of the 4c contract: written to the spec so the dashboard can be built from it, answered 501 until
// the operation is implemented.
var errNotImplemented = &apiError{http.StatusNotImplemented, "not_implemented", "this operation is not implemented yet", 0}

func (h *handlers) GetTopology(context.Context, gen.GetTopologyRequestObject) (gen.GetTopologyResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListClusters(context.Context, gen.ListClustersRequestObject) (gen.ListClustersResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetClusterInventory(context.Context, gen.GetClusterInventoryRequestObject) (gen.GetClusterInventoryResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetClusterModel(context.Context, gen.GetClusterModelRequestObject) (gen.GetClusterModelResponseObject, error) {
	return nil, errNotImplemented
}
