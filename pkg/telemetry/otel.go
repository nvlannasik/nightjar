// Package telemetry sets up OpenTelemetry tracing and carries W3C context over SQS attributes.
package telemetry

import (
	"context"
	"fmt"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"

	"github.com/nvlannasik/nightjar/pkg/config"
)

// Init registers a global TracerProvider and the W3C propagator when OTEL_EXPORTER_OTLP_ENDPOINT
// is set. Otherwise it installs nothing and the returned shutdown is a no-op.
func Init(ctx context.Context, service string) (func(context.Context) error, error) {
	endpoint := config.String("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	if endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(strings.TrimRight(endpoint, "/")+"/v1/traces"))
	if err != nil {
		return nil, fmt.Errorf("otlp exporter: %w", err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(NewRedactingExporter(exp)), sdktrace.WithResource(newResource(service)))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return tp.Shutdown, nil
}

// newResource mirrors the TS preload defaults: version "dev", environment DEPLOYMENT_ENV, then
// NODE_ENV, then "dev".
func newResource(service string) *resource.Resource {
	return resource.NewSchemaless(
		semconv.ServiceName(config.String("OTEL_SERVICE_NAME", service)),
		semconv.ServiceVersion(config.String("SERVICE_VERSION", "dev")),
		semconv.DeploymentEnvironmentName(config.String("DEPLOYMENT_ENV", config.String("NODE_ENV", "dev"))),
	)
}
