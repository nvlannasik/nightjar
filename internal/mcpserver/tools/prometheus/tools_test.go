package prometheus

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

func serve(t *testing.T, routes map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RequestURI())
		body, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func tool(t *testing.T, url, name string) mcpserver.Tool {
	t.Helper()
	cfg := mcpserver.Config{UpstreamTimeout: 5 * time.Second, Prometheus: mcpserver.Upstream{URL: url}}
	for _, tl := range Tools(cfg, nil) {
		if tl.Name == name {
			return tl
		}
	}
	t.Fatalf("no tool %s", name)
	return mcpserver.Tool{}
}

func call(t *testing.T, tl mcpserver.Tool, args mcpserver.Args) string {
	t.Helper()
	v, err := tl.Handle(context.Background(), args)
	if err != nil {
		t.Fatalf("%s: %v", tl.Name, err)
	}
	b, err := response.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestToolsAreTheSixCatalogTools(t *testing.T) {
	got := Tools(mcpserver.Config{}, nil)
	if len(got) != 6 {
		t.Fatalf("got %d tools", len(got))
	}
}

func TestQueryPassesUpstreamDataThroughUnescaped(t *testing.T) {
	srv, seen := serve(t, map[string]string{"/api/v1/query": `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"b":"1","a":"x > y"},"value":[1435781451.781,"1"]}]}}`})
	got := call(t, tool(t, srv.URL, "prometheus_query"), mcpserver.Args{"query": `up > 0 && a`})
	want := `{"resultType":"vector","result":[{"metric":{"b":"1","a":"x > y"},"value":[1435781451.781,"1"]}]}`
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if len(*seen) != 1 || !strings.Contains((*seen)[0], "query=up+%3E+0+%26%26+a") {
		t.Errorf("request %v", *seen)
	}
}

// TestEmptyVectorNoteIsAdditive: resultType/result stay, the note fields follow in the TS order.
func TestEmptyVectorNoteIsAdditive(t *testing.T) {
	srv, _ := serve(t, map[string]string{
		"/api/v1/query":                 `{"status":"success","data":{"resultType":"vector","result":[]}}`,
		"/api/v1/label/__name__/values": `{"status":"success","data":["http_server_requests_total","up"]}`,
	})
	got := call(t, tool(t, srv.URL, "prometheus_query"), mcpserver.Args{"query": `rate(http_requests_total[5m])`})
	want := `{"resultType":"vector","result":[],"emptyResult":"unknown_metric","unknownMetrics":["http_requests_total"],` +
		`"didYouMean":["http_server_requests_total"],"note":"` + "`http_requests_total` does not exist in this Prometheus. " +
		"This empty result means the metric NAME is wrong — not that the value is zero, and not that anything is healthy. " +
		"Did you mean `http_server_requests_total`? prometheus_list_metric_names lists every name that exists.\"}"
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func TestEmptyVectorProbeFailureReturnsPlainResult(t *testing.T) {
	srv, _ := serve(t, map[string]string{"/api/v1/query": `{"status":"success","data":{"resultType":"vector","result":[]}}`})
	got := call(t, tool(t, srv.URL, "prometheus_query"), mcpserver.Args{"query": `up`})
	if got != `{"resultType":"vector","result":[]}` {
		t.Errorf("got %s", got)
	}
}

func TestQueryFutureTimeIsIgnoredAndSaid(t *testing.T) {
	srv, seen := serve(t, map[string]string{"/api/v1/query": `{"status":"success","data":{"resultType":"vector","result":[1]}}`})
	future := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	got := call(t, tool(t, srv.URL, "prometheus_query"), mcpserver.Args{"query": "up", "time": future})
	if !strings.HasPrefix(got, `{"resultType":"vector","result":[1],"timeIgnored":"`+"`time` "+future+" is 120 min in the future") {
		t.Errorf("got %s", got)
	}
	if strings.Contains((*seen)[0], "time=") {
		t.Errorf("time must not be sent: %v", *seen)
	}
}

func TestQueryRangeSendsAllParams(t *testing.T) {
	srv, seen := serve(t, map[string]string{"/api/v1/query_range": `{"status":"success","data":{"resultType":"matrix","result":[{"values":[[1,"2"]]}]}}`})
	got := call(t, tool(t, srv.URL, "prometheus_query_range"), mcpserver.Args{"query": "up", "start": "1", "end": "2", "step": "15s"})
	if got != `{"resultType":"matrix","result":[{"values":[[1,"2"]]}]}` {
		t.Errorf("got %s", got)
	}
	if u := (*seen)[0]; !strings.Contains(u, "start=1") || !strings.Contains(u, "end=2") || !strings.Contains(u, "step=15s") {
		t.Errorf("request %s", u)
	}
}

func TestGetTargetsShape(t *testing.T) {
	srv, seen := serve(t, map[string]string{"/api/v1/targets": `{"status":"success","data":{"activeTargets":[` +
		`{"labels":{"instance":"i1","job":"j1"},"health":"up","lastError":"","lastScrape":"2026-01-01T00:00:00Z","scrapeUrl":"x"},` +
		`{"labels":{"job":"j2"},"health":"down","lastError":"boom <","lastScrape":"t"}],"droppedTargets":[{},{}]}}`})
	got := call(t, tool(t, srv.URL, "prometheus_get_targets"), mcpserver.Args{})
	want := `{"activeTargets":[{"job":"j1","instance":"i1","health":"up","lastError":null,"lastScrape":"2026-01-01T00:00:00Z"},` +
		`{"job":"j2","health":"down","lastError":"boom <","lastScrape":"t"}],"droppedTargets":2}`
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if !strings.Contains((*seen)[0], "state=active") {
		t.Errorf("default state: %v", *seen)
	}
}

func TestGetTargetsWithoutActiveOmitsIt(t *testing.T) {
	srv, _ := serve(t, map[string]string{"/api/v1/targets": `{"status":"success","data":{"droppedTargets":[{}]}}`})
	if got := call(t, tool(t, srv.URL, "prometheus_get_targets"), mcpserver.Args{"state": "dropped"}); got != `{"droppedTargets":1}` {
		t.Errorf("got %s", got)
	}
	srv2, _ := serve(t, map[string]string{"/api/v1/targets": `{"status":"success","data":{"activeTargets":[]}}`})
	if got := call(t, tool(t, srv2.URL, "prometheus_get_targets"), mcpserver.Args{}); got != `{"activeTargets":[],"droppedTargets":0}` {
		t.Errorf("got %s", got)
	}
}

func TestGetRulesShape(t *testing.T) {
	srv, _ := serve(t, map[string]string{"/api/v1/rules": `{"status":"success","data":{"groups":[{"name":"g","file":"f.yml","interval":30,"rules":[` +
		`{"state":"firing","name":"A","query":"x > 1","duration":60,"labels":{"severity":"critical"},"health":"ok","type":"alerting","alerts":[]},` +
		`{"name":"r","query":"sum(x)","health":"ok","type":"recording"}]},{"name":"empty","file":"g","rules":[]}]}}`})
	got := call(t, tool(t, srv.URL, "prometheus_get_rules"), mcpserver.Args{})
	want := `[{"name":"g","file":"f.yml","rules":[` +
		`{"type":"alerting","name":"A","query":"x > 1","duration":60,"severity":"critical","state":"firing","health":"ok"},` +
		`{"type":"recording","name":"r","query":"sum(x)","health":"ok"}]},{"name":"empty","file":"g","rules":[]}]`
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func TestMetadataAndMetricNamesPassThrough(t *testing.T) {
	srv, seen := serve(t, map[string]string{
		"/api/v1/metadata":              `{"status":"success","data":{"up":[{"type":"gauge","help":"a & b","unit":""}]}}`,
		"/api/v1/label/__name__/values": `{"status":"success","data":["a","b"]}`,
	})
	if got := call(t, tool(t, srv.URL, "prometheus_get_metadata"), mcpserver.Args{"metric": "up"}); got != `{"up":[{"type":"gauge","help":"a & b","unit":""}]}` {
		t.Errorf("got %s", got)
	}
	if !strings.Contains((*seen)[0], "metric=up") {
		t.Errorf("request %v", *seen)
	}
	if got := call(t, tool(t, srv.URL, "prometheus_list_metric_names"), mcpserver.Args{}); got != `["a","b"]` {
		t.Errorf("got %s", got)
	}
}

func TestBasicAuthWhenUsernameSet(t *testing.T) {
	var user, pass string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ = r.BasicAuth()
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	cfg := mcpserver.Config{UpstreamTimeout: time.Second, Prometheus: mcpserver.Upstream{URL: srv.URL, Username: "u", Password: "p"}}
	for _, tl := range Tools(cfg, nil) {
		if tl.Name == "prometheus_list_metric_names" {
			_, _ = tl.Handle(context.Background(), mcpserver.Args{})
		}
	}
	if user != "u" || pass != "p" {
		t.Errorf("auth %q %q", user, pass)
	}
}

// Review Focus 5: a dead Prometheus is that tool's error, never the registry's.
func TestPrometheusToolErrorIsToolScoped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream connect error"))
	}))
	defer srv.Close()
	cfg := mcpserver.Config{UpstreamTimeout: time.Second, Prometheus: mcpserver.Upstream{URL: srv.URL}}
	fake := mcpserver.Def("k8s_list_namespaces", func(context.Context, mcpserver.Args) (any, error) {
		return map[string]string{"ok": "yes"}, nil
	})
	reg := mcpserver.NewRegistry(false, append(Tools(cfg, nil), fake)...)

	bad, _ := reg.Find("prometheus_query")
	out := mcpserver.Invoke(context.Background(), bad, []byte(`{"query":"up"}`), 2*time.Second)
	if !out.IsError || out.Text != "Error: Prometheus query failed: 502 upstream connect error" {
		t.Errorf("prometheus: %+v", out)
	}
	k8s, _ := reg.Find("k8s_list_namespaces")
	if out := mcpserver.Invoke(context.Background(), k8s, nil, 2*time.Second); out.IsError || out.Text != `{"ok":"yes"}` {
		t.Errorf("k8s tool must still succeed: %+v", out)
	}
}

func TestClientExportsQueryForCapacityTools(t *testing.T) {
	srv, seen := serve(t, map[string]string{"/api/v1/query": `{"status":"success","data":{"resultType":"vector","result":[]}}`})
	c := NewClient(mcpserver.Config{UpstreamTimeout: time.Second, Prometheus: mcpserver.Upstream{URL: srv.URL}}, nil)
	body, err := c.Query(context.Background(), "up", "")
	if err != nil || string(body) != `{"status":"success","data":{"resultType":"vector","result":[]}}` {
		t.Errorf("got %s %v", body, err)
	}
	if !strings.Contains((*seen)[0], "query=up") {
		t.Errorf("request %v", *seen)
	}
}

// Go services escape < > & in JSON; the agent must still read the PromQL back raw.
func TestQueryUnescapesEscapedUpstreamAnswer(t *testing.T) {
	esc := `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"q":"rate(x[5m]) \u003e 0 \u0026\u0026 y \u003c 1"},"value":[1,"1"]}]}}`
	srv, _ := serve(t, map[string]string{"/api/v1/query": esc})
	got := call(t, tool(t, srv.URL, "prometheus_query"), mcpserver.Args{"query": "up"})
	want := `{"resultType":"vector","result":[{"metric":{"q":"rate(x[5m]) > 0 && y < 1"},"value":[1,"1"]}]}`
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}
