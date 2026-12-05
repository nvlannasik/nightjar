package telemetry

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestInitWithoutEndpointIsNoop(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	shutdown, err := Init(context.Background(), "svc")
	if err != nil || shutdown(context.Background()) != nil {
		t.Fatalf("init err=%v", err)
	}
	if got := InjectSQS(context.Background()); got == nil || len(got) != 0 {
		t.Fatalf("want empty non-nil map, got %v", got)
	}
}

func TestSQSPropagationRoundTrip(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	tp := sdktrace.NewTracerProvider()
	ctx, span := tp.Tracer("t").Start(context.Background(), "send")
	defer span.End()

	attrs := InjectSQS(ctx)
	if *attrs["traceparent"].DataType != "String" {
		t.Fatalf("attrs: %v", attrs)
	}
	got := trace.SpanContextFromContext(ExtractSQS(context.Background(), attrs))
	if got.TraceID() != span.SpanContext().TraceID() || !got.IsRemote() {
		t.Fatalf("trace id %s != %s", got.TraceID(), span.SpanContext().TraceID())
	}
}

func TestExtractWithoutAttributesStartsFresh(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	ctx := ExtractSQS(context.Background(), nil)
	if trace.SpanContextFromContext(ctx).IsValid() {
		t.Fatal("expected no span context")
	}
}
