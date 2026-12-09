package cluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

var clusterTool = regexp.MustCompile(`^(k8s|flux)_`)

// IsClusterTool: Kubernetes and Flux act on a cluster; Prometheus, Loki, Alertmanager and tracing are central.
func IsClusterTool(name string) bool { return clusterTool.MatchString(name) }

// Router is the agent's one mcpclient.Tools when a registry is configured. Cluster tools go to the
// current cluster (the local server, or that cluster's bridge), everything else to the central
// server. No cluster, or one the registry does not know, means no Kubernetes at all: never a silent
// fall back to the central cluster's, whose answer would be about the wrong pods.
type Router struct {
	central mcpclient.Tools
	bridges map[string]mcpclient.Tools
	reg     Registry
}

var _ mcpclient.Tools = (*Router)(nil)

// NewRouter is the router over central and one client per remote cluster name.
func NewRouter(central mcpclient.Tools, bridges map[string]mcpclient.Tools, reg Registry) *Router {
	return &Router{central: central, bridges: bridges, reg: reg}
}

// NewMCP is the router in strict mode; the central client itself otherwise, so single-cluster mode is untouched.
func NewMCP(reg Registry, central mcpclient.Tools, bridgeFor func(Bridge) mcpclient.Tools) mcpclient.Tools {
	if !reg.Strict {
		return central
	}
	m := map[string]mcpclient.Tools{}
	for _, b := range reg.Bridges {
		m[b.Name] = bridgeFor(b)
	}
	return NewRouter(central, m, reg)
}

// Connect connects central, then each bridge; a bridge that is down does not stop the others.
func (r *Router) Connect(ctx context.Context) error {
	if err := r.central.Connect(ctx); err != nil {
		return err
	}
	for name, b := range r.bridges {
		if err := b.Connect(ctx); err != nil {
			slog.Warn("cluster bridge did not connect", "cluster", name, "err", err)
		}
	}
	return nil
}

// Close closes central and every bridge.
func (r *Router) Close() error {
	errs := []error{r.central.Close()}
	for _, b := range r.bridges {
		errs = append(errs, b.Close())
	}
	return errors.Join(errs...)
}

// Ping is central's only: an unreachable bridge must not take the agent's readiness down.
func (r *Router) Ping(ctx context.Context) error { return r.central.Ping(ctx) }

// current is the bound cluster of ctx, "" for none or unset.
func current(ctx context.Context) string {
	name, bound, _ := Current(ctx)
	if !bound {
		return ""
	}
	return name
}

// ListTools is central's non-cluster tools plus the current cluster's cluster tools.
func (r *Router) ListTools(ctx context.Context) ([]llm.ToolDefinition, error) {
	all, err := r.central.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	out := filter(all, false)
	c := current(ctx)
	if c == "" {
		return out, nil
	}
	src := r.bridges[c]
	if c == r.reg.Local {
		src = r.central
	}
	if src == nil {
		return out, nil
	}
	theirs, err := src.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	return append(out, filter(theirs, true)...), nil
}

func filter(tools []llm.ToolDefinition, cluster bool) []llm.ToolDefinition {
	out := []llm.ToolDefinition{}
	for _, t := range tools {
		if IsClusterTool(t.Name) == cluster {
			out = append(out, t)
		}
	}
	return out
}

// CallTool routes one call.
func (r *Router) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if !IsClusterTool(name) {
		return r.central.CallTool(ctx, name, scoped(ctx, name, args))
	}
	names := strings.Join(r.reg.Names, ", ")
	c := current(ctx)
	if c == "" {
		return "", fmt.Errorf("no cluster is bound to this thread, so %s cannot run — ask which cluster (%s)", name, names)
	}
	if c == r.reg.Local {
		return r.central.CallTool(ctx, name, args)
	}
	b := r.bridges[c]
	if b == nil {
		return "", fmt.Errorf("cluster \"%s\" is not in the registry (%s), so %s cannot run", c, names, name)
	}
	out, err := b.CallTool(ctx, name, args)
	if err != nil {
		return "", fmt.Errorf("Kubernetes for %s was unreachable through its bridge: %w", c, err) //nolint:staticcheck // TS text
	}
	return out, nil
}

// scoped holds a central PromQL/LogQL query to the current cluster. No cluster: as written.
func scoped(ctx context.Context, name string, args map[string]any) map[string]any {
	c, lang := current(ctx), QueryLanguage(name)
	q, isStr := args["query"].(string)
	if c == "" || lang == "" || !isStr {
		return args
	}
	scopedQ := ScopeQuery(q, c, lang)
	if scopedQ == q {
		return args
	}
	slog.Debug("query held to cluster", "tool", name, "cluster", c, "query", scopedQ)
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = v
	}
	out["query"] = scopedQ
	return out
}

// LocalTools is the local cluster's tool list in strict mode (a dashboard has no thread to bind a
// cluster, so ListTools under no ambient cluster would see none of the k8s_/flux_ ones).
func LocalTools(ctx context.Context, reg Registry, t mcpclient.Tools) ([]llm.ToolDefinition, error) {
	if !reg.Strict {
		return t.ListTools(ctx)
	}
	l := reg.Local
	if l == "" {
		return t.ListTools(WithCluster(ctx, nil))
	}
	return t.ListTools(WithCluster(ctx, &l))
}
