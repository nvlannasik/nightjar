package trace

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// AllowedAttributes is the whole vocabulary of the agent's spans (TS ALLOWED_ATTRIBUTES). Jaeger's UI
// is a published surface, so spans carry metadata only: never a question, an argument, a result or
// an answer. TestSpansCarryOnlyAllowedAttributes runs the seams and fails on anything else.
var AllowedAttributes = map[string]bool{
	"slack.thread_ts": true, "agent.run_mode": true, "agent.source": true, "agent.delegate": true,
	"alert.namespace": true, "gen_ai.operation.name": true, "gen_ai.request.model": true,
	"gen_ai.usage.input_tokens": true, "gen_ai.usage.output_tokens": true, "gen_ai.tool.name": true,
	"llm.backend": true, "llm.route": true, "tool.result.chars": true, "gate.name": true, "gate.outcome": true,
}

func tracer() oteltrace.Tracer { return otel.Tracer("devops-ai-agent") }

// SpanOpts describes one investigation span.
type SpanOpts struct {
	Mode, Namespace, Source string
	Depth                   int
}

// InvestigateSpan opens the span of one run. A top-level run (Depth 0) is a new trace linked to
// whatever span was active (the webhook acked before the run started); a delegate is a child of its
// parent's. The returned func ends it, marking ERROR (no message: an error can quote what it read)
// when err is non-nil.
func InvestigateSpan(ctx context.Context, thread string, o SpanOpts) (context.Context, func(err error)) {
	attrs := []attribute.KeyValue{
		attribute.String("slack.thread_ts", thread), attribute.String("agent.run_mode", o.Mode), attribute.String("agent.source", o.Source),
	}
	if o.Namespace != "" {
		attrs = append(attrs, attribute.String("alert.namespace", o.Namespace))
	}
	opts := []oteltrace.SpanStartOption{oteltrace.WithSpanKind(oteltrace.SpanKindInternal)}
	if o.Depth > 0 {
		attrs = append(attrs, attribute.Bool("agent.delegate", true))
	} else {
		if sc := oteltrace.SpanContextFromContext(ctx); sc.IsValid() {
			opts = append(opts, oteltrace.WithLinks(oteltrace.Link{SpanContext: sc}))
		}
		opts = append(opts, oteltrace.WithNewRoot())
	}
	ctx, span := tracer().Start(ctx, "investigate", append(opts, oteltrace.WithAttributes(attrs...))...)
	return ctx, func(err error) { endSpan(span, err) }
}

// ProposalSpan opens the span of one remediation proposal (TS withProposalSpan): the RCA's span has
// already ended, so it is a new trace linked to whatever span is active, found beside the RCA's by the
// same slack.thread_ts. The returned func ends it, marking ERROR (no message) when err is non-nil.
func ProposalSpan(ctx context.Context, thread string) (context.Context, func(err error)) {
	var attrs []attribute.KeyValue
	if thread != "" {
		attrs = append(attrs, attribute.String("slack.thread_ts", thread))
	}
	opts := []oteltrace.SpanStartOption{oteltrace.WithSpanKind(oteltrace.SpanKindInternal), oteltrace.WithNewRoot(), oteltrace.WithAttributes(attrs...)}
	if sc := oteltrace.SpanContextFromContext(ctx); sc.IsValid() {
		opts = append(opts, oteltrace.WithLinks(oteltrace.Link{SpanContext: sc}))
	}
	ctx, span := tracer().Start(ctx, "propose_remediation", opts...)
	return ctx, func(err error) { endSpan(span, err) }
}

func endSpan(span oteltrace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}

// OtelTraceID is the active span's trace id (what the dashboard links to Jaeger), or "" with tracing off.
func OtelTraceID(ctx context.Context) string {
	if sc := oteltrace.SpanContextFromContext(ctx); sc.IsValid() {
		return sc.TraceID().String()
	}
	return ""
}

func chatSpan(ctx context.Context) (context.Context, oteltrace.Span) {
	return tracer().Start(ctx, "chat", oteltrace.WithSpanKind(oteltrace.SpanKindClient),
		oteltrace.WithAttributes(attribute.String("gen_ai.operation.name", "chat")))
}

func chatDone(span oteltrace.Span, r llm.Response, err error) {
	if err == nil {
		if r.Model != "" {
			span.SetName("chat " + r.Model)
			span.SetAttributes(attribute.String("gen_ai.request.model", r.Model))
		}
		if r.Usage != nil {
			span.SetAttributes(attribute.Int("gen_ai.usage.input_tokens", r.Usage.InputTokens), attribute.Int("gen_ai.usage.output_tokens", r.Usage.OutputTokens))
		}
		if r.Backend != "" {
			span.SetAttributes(attribute.String("llm.backend", r.Backend))
		}
		if r.Route != "" {
			span.SetAttributes(attribute.String("llm.route", r.Route))
		}
	}
	endSpan(span, err)
}

func toolSpan(ctx context.Context, name string) (context.Context, oteltrace.Span) {
	return tracer().Start(ctx, "execute_tool "+name, oteltrace.WithSpanKind(oteltrace.SpanKindClient),
		oteltrace.WithAttributes(attribute.String("gen_ai.operation.name", "execute_tool"), attribute.String("gen_ai.tool.name", name)))
}

func toolDone(span oteltrace.Span, result string, err error) {
	if err == nil {
		span.SetAttributes(attribute.Int("tool.result.chars", jsstr.Len16(result)))
	}
	endSpan(span, err)
}

// gateEvent is a gate decision as an event on the current span: name and outcome, never the detail.
func gateEvent(ctx context.Context, name, outcome string) {
	oteltrace.SpanFromContext(ctx).AddEvent("gate", oteltrace.WithAttributes(attribute.String("gate.name", name), attribute.String("gate.outcome", outcome)))
}
