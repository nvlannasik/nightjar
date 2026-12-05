package telemetry

import (
	"context"

	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// W3C context rides as SQS message attributes, never in the body (the bodies are cross-repo contracts).
var sqsKeys = []string{"traceparent", "tracestate"}

// InjectSQS returns the trace attributes for ctx; empty (non-nil) when tracing is off.
func InjectSQS(ctx context.Context) map[string]sqstypes.MessageAttributeValue {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	out := map[string]sqstypes.MessageAttributeValue{}
	for _, k := range sqsKeys {
		if v := carrier.Get(k); v != "" {
			out[k] = sqstypes.MessageAttributeValue{DataType: strp("String"), StringValue: strp(v)}
		}
	}
	return out
}

// ExtractSQS returns ctx with the sender's span context; without attributes, ctx is unchanged.
func ExtractSQS(ctx context.Context, attrs map[string]sqstypes.MessageAttributeValue) context.Context {
	carrier := propagation.MapCarrier{}
	for _, k := range sqsKeys {
		if v, ok := attrs[k]; ok && v.StringValue != nil {
			carrier[k] = *v.StringValue
		}
	}
	return otel.GetTextMapPropagator().Extract(ctx, carrier)
}

func strp(s string) *string { return &s }

// StartSQSConsumer opens a CONSUMER span for one received message, parented on the sender's span
// when its attributes carry one (else a new root). The caller ends it; a failure is marked
// without its text, because a tool's error can quote what it read.
func StartSQSConsumer(ctx context.Context, name string, attrs map[string]sqstypes.MessageAttributeValue) (context.Context, trace.Span) {
	return otel.Tracer("sqs-consumer").Start(ExtractSQS(ctx, attrs), name, trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("messaging.system", "aws_sqs"), attribute.String("messaging.operation.type", "process")))
}
