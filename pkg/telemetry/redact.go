package telemetry

import (
	"context"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// urlKeys are the attributes whose query string is cut (TS UrlQueryRedactor): the query is where
// the PromQL/LogQL lives, and Jaeger's UI is a published surface. Paths stay.
var urlKeys = []attribute.Key{"url.full", "http.url", "http.target"}

// NewRedactingExporter wraps next so every span loses the query string of its URL attributes
// before export. The Go SDK has no OnEnding hook to mutate a span, so the exporter does it.
func NewRedactingExporter(next sdktrace.SpanExporter) sdktrace.SpanExporter {
	return redactor{next}
}

type redactor struct{ sdktrace.SpanExporter }

func (r redactor) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	stubs := tracetest.SpanStubsFromReadOnlySpans(spans)
	for i := range stubs {
		stubs[i].Attributes = redactAttrs(stubs[i].Attributes)
	}
	return r.SpanExporter.ExportSpans(ctx, stubs.Snapshots())
}

func redactAttrs(in []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, len(in))
	for i, kv := range in {
		out[i] = kv
		switch {
		case kv.Key == "url.query":
			if kv.Value.Type() == attribute.STRING {
				out[i] = attribute.String("url.query", "")
			}
		case isURLKey(kv.Key) && kv.Value.Type() == attribute.STRING:
			if v := kv.Value.AsString(); strings.Contains(v, "?") {
				out[i] = attribute.String(string(kv.Key), v[:strings.Index(v, "?")])
			}
		}
	}
	return out
}

func isURLKey(k attribute.Key) bool {
	for _, u := range urlKeys {
		if k == u {
			return true
		}
	}
	return false
}
