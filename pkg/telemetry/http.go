package telemetry

import (
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// probes are never traced (TS preload.ts PROBES).
var probes = map[string]bool{"/health": true, "/healthz": true, "/ready": true, "/readyz": true, "/metrics": true}

// spanName is the bare method, as the TS http instrumentation names its spans.
func spanName(_ string, r *http.Request) string { return r.Method }

// HTTPHandler wraps h in a SERVER span per request (parent from an incoming W3C traceparent),
// except for health/metrics probes. With no tracer provider installed it does no work.
func HTTPHandler(h http.Handler, operation string) http.Handler {
	return otelhttp.NewHandler(h, operation,
		otelhttp.WithSpanNameFormatter(spanName),
		otelhttp.WithFilter(func(r *http.Request) bool { return !probes[r.URL.Path] }),
	)
}

// Transport wraps rt in a CLIENT span per request and injects traceparent. Query strings are
// removed on export by NewRedactingExporter. A nil rt means http.DefaultTransport.
func Transport(rt http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(rt, otelhttp.WithSpanNameFormatter(spanName))
}

// PingedTransport is http.DefaultTransport plus HTTP/2 health checks: a connection silent for 10 s
// gets a ping and is closed if unanswered for 5 s, so a link flap cannot leave a dead connection
// serving every later request until the OS gives up. Nothing else differs from the default.
func PingedTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 10 * time.Second, PingTimeout: 5 * time.Second}
	return t
}
