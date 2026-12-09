package trace

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

type fakeLLM struct {
	delay time.Duration
	resp  llm.Response
	err   error
}

func (f fakeLLM) Chat(context.Context, []wire.Message, []wire.ToolDefinition, string) (llm.Response, error) {
	time.Sleep(f.delay)
	return f.resp, f.err
}

type fakeMCP struct{ listed int }

func (f *fakeMCP) Connect(context.Context) error { return nil }
func (f *fakeMCP) Close() error                  { return nil }
func (f *fakeMCP) Ping(context.Context) error    { return nil }
func (f *fakeMCP) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	f.listed++
	return nil, nil
}
func (f *fakeMCP) CallTool(_ context.Context, name string, _ map[string]any) (string, error) {
	if name == "bad" {
		return "", errors.New("boom")
	}
	return "ok:" + name, nil
}

var _ mcpclient.Tools = (*fakeMCP)(nil)

func text(s string) llm.Response {
	return llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: s}}, StopReason: "end_turn"}}
}

func TestInstrumentedClientsRecordUnderTheContextThread(t *testing.T) {
	s, r := rec()
	l := InstrumentLLM(fakeLLM{resp: text("hi")}, r)
	m := &fakeMCP{}
	mc := InstrumentMCP(m, r)
	r.Start("1.1", nil)
	r.Start("1.1/sub-1", nil)
	main := logger.WithCorrelationID(context.Background(), "1.1")
	sub := logger.WithCorrelationID(context.Background(), "1.1/sub-1")
	done := make(chan struct{}, 2)
	go func() { _, _ = l.Chat(main, nil, nil, ""); _, _ = mc.CallTool(main, "a", nil); done <- struct{}{} }()
	go func() {
		_, _ = mc.CallTool(sub, "b", nil)
		_, err := mc.CallTool(sub, "bad", nil)
		_ = err
		done <- struct{}{}
	}()
	<-done
	<-done
	_, _ = mc.ListTools(main) // passes through, records nothing
	_, _ = mc.CallTool(context.Background(), "nothread", nil)
	r.Finish(main, "1.1/sub-1")
	r.Finish(main, "1.1")
	by := func(th string) []string {
		var out []string
		for _, row := range s.rows {
			if row.ThreadTs == th {
				n := ""
				if row.Name != nil {
					n = *row.Name
				}
				out = append(out, row.Kind+":"+n)
			}
		}
		return out
	}
	eq(t, by("1.1"), []string{"start:", "llm:", "tool:a"})
	eq(t, by("1.1/sub-1"), []string{"start:", "tool:b", "tool:bad"})
	if m.listed != 1 {
		t.Fatal("ListTools must pass through")
	}
	for _, row := range s.rows {
		if row.Name != nil && *row.Name == "bad" && row.Payload["error"] != "boom" {
			t.Fatalf("%v", row.Payload)
		}
	}
}

func TestLLMEventShapeAndDuration(t *testing.T) {
	s, r := rec()
	resp := text("hi")
	resp.Backend, resp.Route, resp.Model = "slow", "heavy", "m1"
	resp.Usage = &wire.TokenUsage{InputTokens: 7}
	l := InstrumentLLM(fakeLLM{delay: 30 * time.Millisecond, resp: resp}, r)
	r.Start("1.1", nil)
	r.Skills("1.1", []string{"cert-expiry"})
	ctx := logger.WithCorrelationID(context.Background(), "1.1")
	_, _ = l.Chat(ctx, nil, nil, "")
	r.Finish(ctx, "1.1")
	ev := s.rows[1]
	if *ev.Name != "slow" || ev.Payload["route"] != "heavy" || ev.Payload["model"] != "m1" || ev.Payload["stopReason"] != "end_turn" {
		t.Fatalf("%v", ev.Payload)
	}
	if ms, _ := ev.Payload["ms"].(int64); ms < 25 {
		t.Fatalf("ms=%v", ev.Payload["ms"])
	}
	if sk, _ := ev.Payload["skills"].([]any); len(sk) != 1 || sk[0] != "cert-expiry" {
		t.Fatalf("skills %v", ev.Payload["skills"])
	}
}

func TestWrappingTwiceDoesNotDoubleRecord(t *testing.T) {
	s, r := rec()
	l := InstrumentLLM(InstrumentLLM(fakeLLM{resp: text("x")}, r), r)
	mc := InstrumentMCP(InstrumentMCP(&fakeMCP{}, r), r)
	r.Start("1.1", nil)
	ctx := logger.WithCorrelationID(context.Background(), "1.1")
	_, _ = l.Chat(ctx, nil, nil, "")
	_, _ = mc.CallTool(ctx, "a", nil)
	r.Finish(ctx, "1.1")
	if len(s.rows) != 3 {
		t.Fatalf("rows %d", len(s.rows))
	}
}

func TestSpansCarryOnlyAllowedAttributes(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	old := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(old) })

	_, r := rec()
	resp := text("SECRET-ANSWER")
	resp.Backend, resp.Route, resp.Model = "b", "light", "gpt-x"
	resp.Usage = &wire.TokenUsage{InputTokens: 1200, OutputTokens: 80}
	l := InstrumentLLM(fakeLLM{resp: resp}, r)
	mc := InstrumentMCP(&fakeMCP{}, r)
	r.Start("100.1", nil)
	ctx := logger.WithCorrelationID(context.Background(), "100.1")
	ctx, end := InvestigateSpan(ctx, "100.1", SpanOpts{Mode: "conversation", Namespace: "sample-apps", Source: "bench"})
	_, _ = l.Chat(ctx, []wire.Message{{Role: "user", Content: wire.Content{Text: "SECRET-QUESTION"}}}, nil, "SECRET-SYSTEM")
	_, _ = mc.CallTool(ctx, "k8s_list_pods", map[string]any{"q": "SECRET-ARG"})
	_, _ = mc.CallTool(ctx, "bad", nil)
	r.Gate(ctx, "100.1", "repeat-call", "refused", "SECRET-DETAIL", nil)
	end(nil)

	spans := exp.GetSpans()
	names := map[string]tracetest.SpanStub{}
	for _, s := range spans {
		names[s.Name] = s
	}
	inv, ok := names["investigate"]
	if !ok || names["chat gpt-x"].Name == "" || names["execute_tool k8s_list_pods"].Name == "" {
		t.Fatalf("spans: %v", names)
	}
	if names["chat gpt-x"].Parent.SpanID() != inv.SpanContext.SpanID() {
		t.Fatal("chat must be a child of investigate")
	}
	if names["execute_tool bad"].Status.Code != codes.Error || names["execute_tool bad"].Status.Description != "" {
		t.Fatalf("error status must carry no message: %+v", names["execute_tool bad"].Status)
	}
	if len(inv.Events) != 1 || inv.Events[0].Name != "gate" {
		t.Fatalf("gate event: %+v", inv.Events)
	}
	for _, s := range spans {
		sets := [][]attrKV{toKV(s.Attributes)}
		for _, e := range s.Events {
			sets = append(sets, toKV(e.Attributes))
		}
		for _, set := range sets {
			for _, kv := range set {
				if !AllowedAttributes[kv.k] {
					t.Errorf("attribute %s on %s is not allowed", kv.k, s.Name)
				}
				if strings.Contains(kv.v, "SECRET-") || len(kv.v) > 200 {
					t.Errorf("content leaked into %s on %s", kv.k, s.Name)
				}
			}
		}
	}
	if got := toMap(names["execute_tool k8s_list_pods"].Attributes)["tool.result.chars"]; got != "16" {
		t.Fatalf("tool.result.chars = %q", got)
	}
}

type attrKV struct{ k, v string }

func toKV(in []attribute.KeyValue) (out []attrKV) {
	for _, a := range in {
		out = append(out, attrKV{string(a.Key), a.Value.Emit()})
	}
	return out
}

func toMap(in []attribute.KeyValue) map[string]string {
	m := map[string]string{}
	for _, kv := range toKV(in) {
		m[kv.k] = kv.v
	}
	return m
}
