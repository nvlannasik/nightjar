package mcpclient

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

// A call made under a parent that is valid and NOT sampled carries its traceparent (flag 00), so the server records
// no root trace of its own; a sampled or absent parent changes nothing on the wire.
func TestTraceparentOnlyForUnsampledParent(t *testing.T) {
	f := &fake{addr: "127.0.0.1:0", tps: make(chan string, 64)}
	f.start(t)
	c := connected(t, f, "", fast)
	sc := func(flags trace.TraceFlags) context.Context {
		return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: flags}))
	}
	for name, tc := range map[string]struct {
		ctx  context.Context
		want string
	}{
		"unsampled": {sc(0), "00-01000000000000000000000000000000-0200000000000000-00"},
		"sampled":   {sc(trace.FlagsSampled), ""},
		"no span":   {context.Background(), ""},
	} {
		for len(f.tps) > 0 {
			<-f.tps
		}
		if _, err := c.CallTool(tc.ctx, "echo", map[string]any{}); err != nil {
			t.Fatal(name, err)
		}
		got := ""
		for len(f.tps) > 0 {
			if v := <-f.tps; v != "" {
				got = v
			}
		}
		if got != tc.want {
			t.Errorf("%s: traceparent %q, want %q", name, got, tc.want)
		}
	}
}
