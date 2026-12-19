package app

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// toolSpans counts the execute_tool spans: trace.InstrumentMCP opens one per CallTool, in the same call
// that records the tool event into an open run, so a span is the proof the call went through it.
func toolSpans(t *testing.T) func(name string) int {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	old := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	t.Cleanup(func() { otel.SetTracerProvider(old) })
	return func(name string) int {
		n := 0
		for _, s := range exp.GetSpans() {
			if s.Name == "execute_tool "+name {
				n++
			}
		}
		return n
	}
}

// TS wrapped the agent's ONE MCP client with instrumentMCP at the root, outside withVm
// (agent/index.ts:128): every tool call inside an open run was recorded, the remediator's guard reads,
// dry-runs and approved writes, the change timeline's and correlation's reads, and the vm tools. The
// chain every consumer holds is that instrumented one, and a call through it is recorded exactly once.
func TestEveryConsumerHoldsTheOneInstrumentedChain(t *testing.T) {
	spans := toolSpans(t)
	srv := fakeMCP(t)
	a := build(t, env(t, srv.URL, map[string]string{"VM_AGENT_TOKENS": "vm1=secret"}), external(&slackx.Fake{}))
	ctx := context.Background()

	for name, held := range map[string]mcpclient.Tools{
		"loop": a.loopDeps.MCP, "remediator": a.remediator.Tools, "intake router": a.router.Tools, "lifecycle": a.lifecycle.MCP.(mcpclient.Tools),
	} {
		if held != a.tools {
			t.Errorf("the %s does not hold the agent's one chain", name)
		}
	}
	if _, err := a.remediator.Tools.CallTool(ctx, "k8s_list_pods", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if n := spans("k8s_list_pods"); n != 1 {
		t.Errorf("a remediator tool call opened %d execute_tool spans, want 1: its calls are not recorded", n)
	}
	_, _ = a.tools.CallTool(ctx, "node_host_snapshot", map[string]any{"node": "vm1"})
	if n := spans("node_host_snapshot"); n != 1 {
		t.Errorf("a vm virtual tool call opened %d execute_tool spans, want 1: instrumentMCP must sit outside withVm", n)
	}
}
