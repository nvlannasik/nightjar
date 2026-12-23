package app

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	wirellm "github.com/nvlannasik/nightjar/pkg/llm"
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

type sampleListing struct{ mcpclient.Tools }

func (sampleListing) ListTools(ctx context.Context) ([]wirellm.ToolDefinition, error) {
	sc := trace.SpanContextFromContext(ctx)
	return []wirellm.ToolDefinition{{Name: fmt.Sprintf("valid=%v sampled=%v", sc.IsValid(), sc.IsSampled())}}, nil
}

// The two page reads of build.go (the local tool list and the cluster model's peek) carry an unsampled parent too:
// without it each is a root trace of its own in the MCP server.
func TestTheTopologyPageReadsCarryAnUnsampledParent(t *testing.T) {
	a := &Agent{tools: sampleListing{}}
	tools, err := a.listLocalTools(t.Context())
	if err != nil || len(tools) != 1 || tools[0].Name != "valid=true sampled=false" {
		t.Errorf("tool list: %+v %v", tools, err)
	}
	seen := make(chan trace.SpanContext, 1)
	a.models = onboarding.NewClusterModelCache(func(ctx context.Context, _, _ string) *onboarding.ClusterModel {
		seen <- trace.SpanContextFromContext(ctx)
		return nil
	}, 0, nil)
	a.peekModel(t.Context(), "dev", "")
	select {
	case sc := <-seen:
		if !sc.IsValid() || sc.IsSampled() {
			t.Errorf("model build: valid=%v sampled=%v", sc.IsValid(), sc.IsSampled())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the model build never ran")
	}
}
