package k8s

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"k8s.io/client-go/rest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The tracing transport wraps the client but Retry-After is still stripped: one request on a
// 500 + Retry-After, and the call is traced.
func TestK8sTransportChainKeepsNoRetry(t *testing.T) {
	mem := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(mem))
	old := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(old); _ = tp.Shutdown(context.Background()) })

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, err := FromREST(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Kube.CoreV1().Pods("x").List(context.Background(), metav1.ListOptions{})
	if hits.Load() != 1 {
		t.Errorf("want 1 request, got %d", hits.Load())
	}
	if len(mem.GetSpans()) != 1 {
		t.Errorf("want 1 client span, got %d", len(mem.GetSpans()))
	}
}
