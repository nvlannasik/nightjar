package telemetry

import (
	"context"

	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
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
