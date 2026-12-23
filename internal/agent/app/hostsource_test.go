package app

import (
	"context"
	"fmt"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

// boundTools answers with the cluster its context is bound to.
type boundTools struct{ mcpclient.Tools }

func (boundTools) CallTool(ctx context.Context, name string, _ map[string]any) (string, error) {
	c, bound, set := cluster.Current(ctx)
	if !set {
		return name + " unbound", nil
	}
	if !bound {
		return name + " none", nil
	}
	return name + " " + c, nil
}

func TestHostsSourceBindsTheClusterOfARegistryAgent(t *testing.T) {
	a := &Agent{}
	a.reg = cluster.Registry{Strict: true, Local: "dev", Names: []string{"dev", "stg"}}
	s := hostsSource{a: a}
	if _, err := s.Tool(t.Context(), "dev", "k8s_list_nodes", nil); err == nil {
		t.Error("a read before MCP is connected must fail, not panic")
	}
	a.tools = boundTools{}
	for _, c := range []string{"dev", "stg"} {
		if got, _ := s.Tool(t.Context(), c, "k8s_list_nodes", nil); got != "k8s_list_nodes "+c {
			t.Errorf("%s: %q", c, got)
		}
	}
	if c := a.hostClusters(); len(c.Names) != 2 || c.Local != "dev" {
		t.Errorf("%+v", c)
	}
}

func TestHostsSourceOfAnAgentWithoutARegistryReadsTheOneCluster(t *testing.T) {
	a := &Agent{tools: boundTools{}}
	if got, _ := (hostsSource{a: a}).Tool(t.Context(), hosts.LocalName, "k8s_list_nodes", nil); got != "k8s_list_nodes unbound" {
		t.Errorf("%q", got)
	}
	if c := a.hostClusters(); len(c.Names) != 0 || c.Local != "" {
		t.Errorf("%+v", c)
	}
}

type sampledTools struct{ mcpclient.Tools }

func (sampledTools) CallTool(ctx context.Context, _ string, _ map[string]any) (string, error) {
	sc := trace.SpanContextFromContext(ctx)
	return fmt.Sprintf("valid=%v sampled=%v", sc.IsValid(), sc.IsSampled()), nil
}

// A page's read carries an unsampled parent: the tracer and the MCP server both leave it out.
func TestAPageReadOfTheClusterCarriesAnUnsampledParent(t *testing.T) {
	a := &Agent{tools: sampledTools{}}
	if got, _ := (hostsSource{a: a}).Tool(t.Context(), hosts.LocalName, "k8s_list_nodes", nil); got != "valid=true sampled=false" {
		t.Errorf("%q", got)
	}
}
