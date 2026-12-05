package tracing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/response"
)

func js(t *testing.T, v any) string {
	t.Helper()
	b, err := response.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func tools(t *testing.T, kind, url string) map[string]mcpserver.Tool {
	t.Helper()
	cfg := mcpserver.Config{UpstreamTimeout: 2 * time.Second, TracingBackend: kind, Tracing: mcpserver.Upstream{URL: url}}
	m := map[string]mcpserver.Tool{}
	for _, tl := range Tools(cfg, nil) {
		m[tl.Name] = tl
	}
	return m
}

func serve(t *testing.T, body string) (*httptest.Server, *http.Request) {
	t.Helper()
	var last http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = *r
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &last
}

// Ports adapters.test.ts "normalizeOtlp flattens batches, derives service/duration/error".
func TestNormalizeOtlpFlattensBatches(t *testing.T) {
	otlp := `{"batches":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"payment"}}]},` +
		`"scopeSpans":[{"spans":[{"spanId":"a1","parentSpanId":"","name":"POST /charge",` +
		`"startTimeUnixNano":"1000000000","endTimeUnixNano":"1500000000","status":{"code":2}}]}]}]}`
	tr, err := normalizeOtlp("trace-1", []byte(otlp))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"traceId":"trace-1","durationMs":500,"spanCount":1,"spans":[{"spanId":"a1","service":"payment",` +
		`"name":"POST /charge","durationMs":500,"startTime":"1970-01-01T00:00:01.000Z","error":true}]}`
	if got := js(t, tr); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// Ports "normalizeOtlp accepts the resourceSpans alias and STATUS_CODE_ERROR string".
func TestNormalizeOtlpResourceSpansAliasAndStatusString(t *testing.T) {
	otlp := `{"resourceSpans":[{"resource":{"attributes":[]},"scopeSpans":[{"spans":[` +
		`{"spanId":"x","name":"q","startTimeUnixNano":"0","endTimeUnixNano":"0","status":{"code":"STATUS_CODE_ERROR"}}]}]}]}`
	tr, err := normalizeOtlp("t", []byte(otlp))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"traceId":"t","durationMs":0,"spanCount":1,"spans":[{"spanId":"x","service":"unknown","name":"q",` +
		`"durationMs":0,"startTime":"1970-01-01T00:00:00.000Z","error":true}]}`
	if got := js(t, tr); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A junk timestamp is "" and drops out of the trace's bounds, never an error.
func TestNormalizeOtlpJunkTimestampIsEmptyAndExcludedFromBounds(t *testing.T) {
	otlp := `{"batches":[{"scopeSpans":[{"spans":[` +
		`{"spanId":"a","name":"n","parentSpanId":"p","startTimeUnixNano":"2000000000","endTimeUnixNano":"3000000000"},` +
		`{"spanId":"b","name":"m"}]}]}]}`
	tr, err := normalizeOtlp("t", []byte(otlp))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"traceId":"t","durationMs":1000,"spanCount":2,"spans":[` +
		`{"spanId":"a","parentSpanId":"p","service":"unknown","name":"n","durationMs":1000,"startTime":"1970-01-01T00:00:02.000Z","error":false},` +
		`{"spanId":"b","service":"unknown","name":"m","durationMs":0,"startTime":"","error":false}]}`
	if got := js(t, tr); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// Ports "jaeger getTrace maps spans, parent via CHILD_OF, error tags, microsecond duration".
func TestJaegerGetTraceMapsSpans(t *testing.T) {
	srv, last := serve(t, `{"data":[{"traceID":"tr","processes":{"p1":{"serviceName":"api"},"p2":{"serviceName":"db"}},"spans":[`+
		`{"spanID":"root","operationName":"GET /x","processID":"p1","duration":2000,"startTime":1000000,"references":[],"tags":[]},`+
		`{"spanID":"child","operationName":"SELECT","processID":"p2","duration":1500,"startTime":1100000,`+
		`"references":[{"refType":"CHILD_OF","spanID":"root"}],"tags":[{"key":"error","value":true}]}]}]}`)
	out, err := tools(t, "jaeger", srv.URL)["tracing_get_trace"].Handle(context.Background(), mcpserver.Args{"traceId": "tr"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"traceId":"tr","durationMs":101.5,"spanCount":2,"spans":[` +
		`{"spanId":"root","service":"api","name":"GET /x","durationMs":2,"startTime":"1970-01-01T00:00:01.000Z","error":false},` +
		`{"spanId":"child","parentSpanId":"root","service":"db","name":"SELECT","durationMs":1.5,"startTime":"1970-01-01T00:00:01.100Z","error":true}]}`
	if got := js(t, out); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if last.URL.Path != "/api/traces/tr" {
		t.Errorf("path %s", last.URL.Path)
	}
}

func TestJaegerGetTraceNotFoundIsEmptyTrace(t *testing.T) {
	srv, _ := serve(t, `{"data":null}`)
	out, err := tools(t, "jaeger", srv.URL)["tracing_get_trace"].Handle(context.Background(), mcpserver.Args{"traceId": "zz"})
	if err != nil || js(t, out) != `{"traceId":"zz","durationMs":0,"spanCount":0,"spans":[]}` {
		t.Errorf("got %s %v", js(t, out), err)
	}
}

func TestJaegerErrorTags(t *testing.T) {
	cases := map[string]bool{
		`[{"key":"error","value":"true"}]`:             true,
		`[{"key":"otel.status_code","value":"ERROR"}]`: true,
		`[{"key":"http.status_code","value":503}]`:     true,
		`[{"key":"http.status_code","value":"500"}]`:   true,
		`[{"key":"http.status_code","value":200}]`:     false,
		`[{"key":"error","value":false}]`:              false,
		`null`:                                         false,
	}
	for tags, want := range cases {
		if got := jaegerError([]byte(tags)); got != want {
			t.Errorf("%s: got %v", tags, got)
		}
	}
}

// Ports "jaeger search requires a service".
func TestJaegerSearchRequiresAService(t *testing.T) {
	_, err := tools(t, "jaeger", "http://unused")["tracing_search"].Handle(context.Background(), mcpserver.Args{})
	var ve *mcpserver.ValidationError
	if err == nil || !strings.Contains(err.Error(), "requires a 'service'") || !asValidation(err, &ve) {
		t.Errorf("got %v", err)
	}
}

func asValidation(err error, ve **mcpserver.ValidationError) bool {
	v, ok := err.(*mcpserver.ValidationError)
	*ve = v
	return ok
}

func TestJaegerSearchMapsSummariesAndParams(t *testing.T) {
	srv, last := serve(t, `{"data":[{"traceID":"t1","processes":{"p1":{"serviceName":"api"}},"spans":[`+
		`{"spanID":"c","processID":"p1","operationName":"child","duration":10,"startTime":5,"references":[{"refType":"CHILD_OF","spanID":"r"}]},`+
		`{"spanID":"r","processID":"p1","operationName":"GET /","duration":4200,"startTime":1500000,"references":[]}]}]}`)
	out, err := tools(t, "jaeger", srv.URL)["tracing_search"].Handle(context.Background(),
		mcpserver.Args{"service": "api", "minDurationMs": float64(100), "start": "5", "end": "9", "limit": float64(3)})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"traceId":"t1","rootService":"api","rootName":"GET /","durationMs":4.2,"startTime":"1970-01-01T00:00:01.500Z"}]`
	if got := js(t, out); got != want {
		t.Errorf("got %s", got)
	}
	q := last.URL.Query()
	if q.Get("service") != "api" || q.Get("start") != "5000000" || q.Get("end") != "9000000" || q.Get("limit") != "3" || q.Get("minDuration") != "100ms" {
		t.Errorf("params %v", q)
	}
}

// Ports "tempo searchTraces builds TraceQL and maps summaries".
func TestTempoSearchBuildsTraceQLAndMapsSummaries(t *testing.T) {
	srv, last := serve(t, `{"traces":[{"traceID":"z","rootServiceName":"api","rootTraceName":"GET /","durationMs":42,"startTimeUnixNano":"1000000000"},`+
		`{"traceID":"y"}]}`)
	out, err := tools(t, "tempo", srv.URL)["tracing_search"].Handle(context.Background(),
		mcpserver.Args{"service": "api", "minDurationMs": float64(100), "start": "5", "end": "9", "limit": float64(3)})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"traceId":"z","rootService":"api","rootName":"GET /","durationMs":42,"startTime":"1970-01-01T00:00:01.000Z"},` +
		`{"traceId":"y","rootService":"","rootName":"","durationMs":0,"startTime":""}]`
	if got := js(t, out); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	q := last.URL.Query()
	if q.Get("q") != `{resource.service.name="api" && duration>100ms}` || q.Get("start") != "5" || q.Get("end") != "9" || q.Get("limit") != "3" {
		t.Errorf("params %v", q)
	}
}

func TestTempoSearchAllSpansAndDefaultWindow(t *testing.T) {
	srv, last := serve(t, `{}`)
	now = func() time.Time { return time.Unix(10000, 0) }
	defer func() { now = time.Now }()
	out, err := tools(t, "tempo", srv.URL)["tracing_search"].Handle(context.Background(), mcpserver.Args{})
	if err != nil || js(t, out) != `[]` {
		t.Errorf("got %s %v", js(t, out), err)
	}
	q := last.URL.Query()
	if q.Get("q") != "{}" || q.Get("start") != "6400" || q.Get("end") != "10000" || q.Get("limit") != "20" {
		t.Errorf("params %v", q)
	}
}

func TestSearchRejectsAnUnparseableTime(t *testing.T) {
	_, err := tools(t, "tempo", "http://unused")["tracing_search"].Handle(context.Background(), mcpserver.Args{"start": "yesterday"})
	if err == nil || err.Error() != `Invalid time "yesterday" — use RFC3339 or Unix seconds` {
		t.Errorf("got %v", err)
	}
}

func TestTempoGetTraceAndListServices(t *testing.T) {
	srv, last := serve(t, `{"batches":[]}`)
	tl := tools(t, "tempo", srv.URL)
	out, err := tl["tracing_get_trace"].Handle(context.Background(), mcpserver.Args{"traceId": "abc"})
	if err != nil || js(t, out) != `{"traceId":"abc","durationMs":0,"spanCount":0,"spans":[]}` || last.URL.Path != "/api/traces/abc" {
		t.Errorf("got %s %v %s", js(t, out), err, last.URL.Path)
	}
	srv2, last2 := serve(t, `{"tagValues":["a","b"]}`)
	out, err = tools(t, "tempo", srv2.URL)["tracing_list_services"].Handle(context.Background(), mcpserver.Args{})
	if err != nil || js(t, out) != `["a","b"]` || last2.URL.Path != "/api/search/tag/service.name/values" {
		t.Errorf("got %s %v", js(t, out), err)
	}
	srv3, _ := serve(t, `{"data":null}`)
	out, err = tools(t, "jaeger", srv3.URL)["tracing_list_services"].Handle(context.Background(), mcpserver.Args{})
	if err != nil || js(t, out) != `[]` {
		t.Errorf("got %s %v", js(t, out), err)
	}
}

func TestBackendConfigErrorsAreValidationErrors(t *testing.T) {
	_, err := tools(t, "tempo", "")["tracing_list_services"].Handle(context.Background(), mcpserver.Args{})
	if err == nil || err.Error() != "Tracing not configured — set TRACING_URL (and TRACING_BACKEND=tempo|jaeger)" {
		t.Errorf("got %v", err)
	}
	_, err = tools(t, "zipkin", "http://x")["tracing_list_services"].Handle(context.Background(), mcpserver.Args{})
	if err == nil || err.Error() != `Unknown TRACING_BACKEND "zipkin" — use tempo or jaeger` {
		t.Errorf("got %v", err)
	}
}

func TestUpstreamFailureIsWrapped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }))
	defer srv.Close()
	_, err := tools(t, "tempo", srv.URL)["tracing_get_trace"].Handle(context.Background(), mcpserver.Args{"traceId": "nope"})
	if err == nil || err.Error() != "Failed to get trace nope: Request failed with status code 404" {
		t.Errorf("got %v", err)
	}
}
