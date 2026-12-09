// Package cluster is multi-cluster routing: which clusters exist, which one a piece of work is
// about, which MCP server a tool call goes to, and holding central PromQL/LogQL to the bound cluster.
package cluster

import (
	"context"
	"fmt"
	"regexp"

	"github.com/nvlannasik/nightjar/internal/agent/config"
)

// Bridge is a remote cluster: an SQS bridge (RequestQueue) or an MCP server over HTTP (URL).
type Bridge struct{ Name, RequestQueue, URL string }

// Registry is the clusters the agent knows. Strict off = the single-cluster agent, untouched.
type Registry struct {
	Local   string // the cluster the agent's own MCP server reads; "" = none
	Bridges []Bridge
	Strict  bool
	Names   []string // local first, then the bridges (SQS, then HTTP)
}

var localName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// NewRegistry builds the registry from the MCP config; the errors are the TS ones.
func NewRegistry(cfg config.MCP) (Registry, error) {
	var bridges []Bridge
	for _, s := range cfg.SQSClusters {
		for _, h := range cfg.HTTPClusters {
			if h.Name == s.Name {
				return Registry{}, fmt.Errorf(`cluster "%s" is in both MCP_SQS_CLUSTERS and MCP_HTTP_CLUSTERS — one transport per cluster`, s.Name)
			}
		}
		bridges = append(bridges, Bridge{Name: s.Name, RequestQueue: s.RequestQueue})
	}
	for _, h := range cfg.HTTPClusters {
		bridges = append(bridges, Bridge{Name: h.Name, URL: h.URL})
	}
	local := cfg.LocalCluster
	if local != "" {
		if !localName.MatchString(local) {
			return Registry{}, fmt.Errorf(`MCP_LOCAL_CLUSTER: bad cluster name "%s" (lowercase letters, digits, -)`, local)
		}
		for _, b := range bridges {
			if b.Name == local {
				return Registry{}, fmt.Errorf(`MCP_LOCAL_CLUSTER "%s" is also a remote cluster in MCP_SQS_CLUSTERS / MCP_HTTP_CLUSTERS`, local)
			}
		}
	}
	r := Registry{Local: local, Bridges: bridges, Strict: local != "" || len(bridges) > 0}
	if local != "" {
		r.Names = append(r.Names, local)
	}
	for _, b := range bridges {
		r.Names = append(r.Names, b.Name)
	}
	return r, nil
}

type ctxKey struct{}

// WithCluster binds ctx to a cluster. A nil name is "no cluster" on purpose (TS null: an unbound
// thread, an unlabelled alert); a ctx never passed here is unset (TS undefined). Children inherit.
func WithCluster(ctx context.Context, name *string) context.Context {
	return context.WithValue(ctx, ctxKey{}, name)
}

// Current reports the cluster ctx is bound to: bound=false with set=true is "none on purpose".
func Current(ctx context.Context) (name string, bound, set bool) {
	p, ok := ctx.Value(ctxKey{}).(*string)
	if !ok {
		return "", false, false
	}
	if p == nil {
		return "", false, true
	}
	return *p, true, true
}

// StoredCluster is a database row's cluster: "" (NULL) is everything written before multi-cluster,
// which is the local cluster.
func StoredCluster(stored string, reg Registry) string {
	if stored == "" {
		return reg.Local
	}
	return stored
}
