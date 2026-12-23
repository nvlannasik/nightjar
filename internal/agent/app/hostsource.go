package app

import (
	"context"
	"errors"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// hostsSource is what the Hosts page reads: rows and history from a store over the API's own pool, and MCP
// reads through the agent's shared client. The API is built before the MCP clients, so the client is looked
// up when a read is made, not when the source is.
type hostsSource struct {
	*vm.Store
	a *Agent
}

var _ hosts.Source = hostsSource{}

// Tool reads one tool of clusterName. A registry agent binds the context to the cluster, which is what routes
// the call; an agent without one has a single cluster and the plain context goes to it.
func (s hostsSource) Tool(ctx context.Context, clusterName, tool string, args map[string]any) (string, error) {
	if s.a.tools == nil {
		return "", errors.New("MCP is not connected")
	}
	ctx = telemetry.Unsampled(ctx) // a page's read makes no trace of its own
	if s.a.reg.Strict {
		ctx = cluster.WithCluster(ctx, &clusterName)
	}
	return s.a.tools.CallTool(ctx, tool, args)
}

// hostClusters are the clusters the page reads: the registry's, or none (one cluster named local).
func (a *Agent) hostClusters() hosts.Clusters {
	if !a.reg.Strict {
		return hosts.Clusters{}
	}
	return hosts.Clusters{Names: a.reg.Names, Local: a.reg.Local}
}
