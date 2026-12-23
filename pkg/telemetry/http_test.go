package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// install sets a global provider that exports through the redactor into memory, and restores the
// previous global state when the test ends.
func install(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	mem := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(NewRedactingExporter(mem)))
	oldTP, oldProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(oldTP)
		otel.SetTextMapPropagator(oldProp)
		_ = tp.Shutdown(context.Background())
	})
	return mem
}

func attrMap(s tracetest.SpanStub) map[string]string {
	m := map[string]string{}
	for _, kv := range s.Attributes {
		m[string(kv.Key)] = kv.Value.Emit()
	}
	return m
}

func TestServerSpanPerMCPRequest(t *testing.T) {
	mem := install(t)
	h := HTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }), "mcp")

	req := httptest.NewRequest("POST", "/mcp", nil)
	req.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	h.ServeHTTP(httptest.NewRecorder(), req)
	for _, p := range []string{"/health", "/healthz", "/ready", "/readyz", "/metrics"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p+"?x=1", nil))
	}

	spans := mem.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("want 1 span (probes ignored), got %d", len(spans))
	}
	s := spans[0]
	if s.SpanKind != trace.SpanKindServer || s.Name != "POST" {
		t.Errorf("kind=%v name=%q", s.SpanKind, s.Name)
	}
	if s.Parent.TraceID().String() != "0af7651916cd43dd8448eb211c80319c" || !s.Parent.IsRemote() {
		t.Errorf("parent not taken from traceparent: %v", s.Parent)
	}
}

func TestClientSpanURLHasNoQuery(t *testing.T) {
	mem := install(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer up.Close()
	c := &http.Client{Transport: Transport(http.DefaultTransport)}
	res, err := c.Get(up.URL + "/api/v1/query?query=sum(rate(x[5m]))")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	spans := mem.GetSpans()
	if len(spans) != 1 || spans[0].SpanKind != trace.SpanKindClient || spans[0].Name != "GET" {
		t.Fatalf("spans: %+v", spans)
	}
	a := attrMap(spans[0])
	if a["url.full"] != up.URL+"/api/v1/query" {
		t.Errorf("url.full=%q", a["url.full"])
	}
	for k, v := range a {
		if strings.Contains(v, "query=") || strings.Contains(v, "rate(") {
			t.Errorf("attribute %s leaks the query: %q", k, v)
		}
	}
}

// redact.test.ts ported: the four URL attributes lose their query; other attributes are untouched.
func TestRedactingExporterCases(t *testing.T) {
	q := "sum(rate(x[5m]))"
	cases := []struct {
		name string
		in   []attribute.KeyValue
		want map[string]string
	}{
		{"url attributes lose their query", []attribute.KeyValue{
			attribute.String("url.full", "http://p:9090/api/v1/query?query="+q),
			attribute.String("http.url", "http://p:9090/api/v1/query?query="+q),
			attribute.String("http.target", "/api/v1/query?query="+q),
			attribute.String("url.query", "query="+q),
		}, map[string]string{
			"url.full": "http://p:9090/api/v1/query", "http.url": "http://p:9090/api/v1/query",
			"http.target": "/api/v1/query", "url.query": "",
		}},
		{"no url attributes is unchanged", []attribute.KeyValue{
			attribute.String("k8s.namespace.name", "prod"),
			attribute.String("url.path", "/api/v1/namespaces/prod/pods"),
		}, map[string]string{"k8s.namespace.name": "prod", "url.path": "/api/v1/namespaces/prod/pods"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mem := tracetest.NewInMemoryExporter()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(NewRedactingExporter(mem)))
			_, sp := tp.Tracer("t").Start(context.Background(), "GET")
			sp.SetAttributes(c.in...)
			sp.End()
			got := attrMap(mem.GetSpans()[0])
			if len(got) != len(c.want) {
				t.Fatalf("got %v want %v", got, c.want)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Errorf("%s=%q want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestResourceDefaultsLikeTS(t *testing.T) {
	for _, k := range []string{"OTEL_SERVICE_NAME", "SERVICE_VERSION", "DEPLOYMENT_ENV", "NODE_ENV"} {
		t.Setenv(k, "")
	}
	got := map[string]string{}
	for _, kv := range newResource("devops-mcp-server").Attributes() {
		got[string(kv.Key)] = kv.Value.Emit()
	}
	want := map[string]string{"service.name": "devops-mcp-server", "service.version": "dev", "deployment.environment.name": "dev"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s=%q want %q", k, got[k], v)
		}
	}
	t.Setenv("NODE_ENV", "production")
	for _, kv := range newResource("x").Attributes() {
		if kv.Key == "deployment.environment.name" && kv.Value.Emit() != "production" {
			t.Errorf("NODE_ENV fallback: %v", kv.Value.Emit())
		}
	}
	t.Setenv("DEPLOYMENT_ENV", "prd")
	for _, kv := range newResource("x").Attributes() {
		if kv.Key == "deployment.environment.name" && kv.Value.Emit() != "prd" {
			t.Errorf("DEPLOYMENT_ENV wins: %v", kv.Value.Emit())
		}
	}
}

func TestPingedTransportHealthChecksHTTP2(t *testing.T) {
	h := PingedTransport().HTTP2
	if h == nil || h.SendPingTimeout != 10*time.Second || h.PingTimeout != 5*time.Second {
		t.Fatalf("HTTP2 = %+v, want 10s send / 5s ping timeouts", h)
	}
}

// A read made for a page is not an investigation: under Unsampled the client leaves no span, and the server
// that receives its traceparent (flag 00) leaves none either.
func TestUnsampledReadLeavesNoSpanOnEitherSide(t *testing.T) {
	mem := install(t)
	up := httptest.NewServer(HTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }), "mcp"))
	defer up.Close()
	call := func(ctx context.Context) {
		req, _ := http.NewRequestWithContext(ctx, "POST", up.URL+"/mcp", nil)
		resp, err := (&http.Client{Transport: Transport(nil)}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	call(Unsampled(context.Background()))
	if n := len(mem.GetSpans()); n != 0 {
		t.Fatalf("%d spans for an unsampled read", n)
	}
	call(context.Background())
	if n := len(mem.GetSpans()); n != 2 {
		t.Fatalf("an ordinary call records client and server: %d", n)
	}
}
