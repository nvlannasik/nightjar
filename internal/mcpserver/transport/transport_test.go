package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

func fakeRegistry() *mcpserver.Registry {
	return mcpserver.NewRegistry(false,
		mcpserver.Def("k8s_list_namespaces", func(context.Context, mcpserver.Args) (any, error) {
			return map[string]any{"namespaces": []string{"a"}}, nil
		}),
		mcpserver.Def("k8s_list_pods", func(context.Context, mcpserver.Args) (any, error) {
			return nil, errors.New("boom")
		}),
	)
}

func connect(t *testing.T, cfg mcpserver.Config, header string) (*mcp.ClientSession, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(HTTPHandler(fakeRegistry(), cfg))
	t.Cleanup(srv.Close)
	hc := srv.Client()
	if header != "" {
		hc.Transport = headerRT{header}
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: hc, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, srv
}

type headerRT struct{ auth string }

func (h headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", h.auth)
	return http.DefaultTransport.RoundTrip(r)
}

func compact(t *testing.T, b []byte) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestHTTPListToolsMatchesRegistry(t *testing.T) {
	cs, _ := connect(t, mcpserver.Config{}, "")
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]mcpserver.Tool{}
	for _, tl := range fakeRegistry().List() {
		want[tl.Name] = tl
	}
	if len(res.Tools) != len(want) {
		t.Fatalf("%d tools, want %d", len(res.Tools), len(want))
	}
	for _, got := range res.Tools {
		w := want[got.Name]
		gs, _ := json.Marshal(got.InputSchema)
		var a, b any // the client decodes to a map, so key order is lost here; the wire test checks bytes
		_ = json.Unmarshal(gs, &a)
		_ = json.Unmarshal(w.AdvertisedSchema, &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: schema\n got %s\nwant %s", got.Name, gs, w.AdvertisedSchema)
		}
		if got.Description != w.Description {
			t.Errorf("%s: description differs", got.Name)
		}
	}
}

func TestHTTPCallToolTextAndIsError(t *testing.T) {
	cs, _ := connect(t, mcpserver.Config{}, "")
	ok, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "k8s_list_namespaces", Arguments: map[string]any{}})
	if err != nil || ok.IsError || len(ok.Content) != 1 || ok.Content[0].(*mcp.TextContent).Text != `{"namespaces":["a"]}` {
		t.Fatalf("ok call: %+v %v", ok, err)
	}
	bad, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "k8s_list_pods", Arguments: map[string]any{}})
	if err != nil || !bad.IsError || !strings.Contains(bad.Content[0].(*mcp.TextContent).Text, "boom") {
		t.Fatalf("failing call: %+v %v", bad, err)
	}
}

func TestHTTPAuth(t *testing.T) {
	srv := httptest.NewServer(HTTPHandler(fakeRegistry(), mcpserver.Config{AuthToken: "s3cret"}))
	defer srv.Close()
	post := func(auth string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(`{}`))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if c := post(""); c != 401 {
		t.Errorf("no bearer: %d", c)
	}
	if c := post("Bearer nope"); c != 401 {
		t.Errorf("wrong bearer: %d", c)
	}
	if c := post("Bearer s3cret"); c == 401 {
		t.Errorf("right bearer rejected")
	}
	resp, err := http.Get(srv.URL + "/health")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("/health must be open: %v %v", resp, err)
	}
	_ = resp.Body.Close()
}

func TestHealthCountsTools(t *testing.T) {
	srv := httptest.NewServer(HTTPHandler(fakeRegistry(), mcpserver.Config{}))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if compact(t, b) != `{"status":"ok","tools":2}` {
		t.Fatalf("body %s", b)
	}
}

func TestStartupProbeNeverFails(t *testing.T) {
	var buf bytes.Buffer
	slogTo(&buf)
	cfg := mcpserver.Config{}
	cfg.Prometheus.URL = "http://127.0.0.1:1"
	cfg.Alertmanager.URL = "http://127.0.0.1:1"
	cfg.Loki.URL = "http://127.0.0.1:1"
	ProbeUpstreams(context.Background(), cfg)
	if !strings.Contains(buf.String(), "UNREACHABLE") {
		t.Fatalf("log: %s", buf.String())
	}
}

// The client above decodes schemas into maps; this reads the wire to prove byte equality.
func TestHTTPListToolsWireBytes(t *testing.T) {
	srv := httptest.NewServer(HTTPHandler(fakeRegistry(), mcpserver.Config{}))
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	for _, tl := range fakeRegistry().List() {
		if !strings.Contains(string(body), compact(t, tl.AdvertisedSchema)) {
			t.Errorf("%s: advertised schema not on the wire byte for byte:\n%s", tl.Name, body)
		}
	}
}

func TestHTTPUnknownToolIsToolError(t *testing.T) {
	cs, _ := connect(t, mcpserver.Config{}, "")
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "nope", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("want a tool result, got JSON-RPC error: %v", err)
	}
	if !res.IsError || len(res.Content) != 1 || res.Content[0].(*mcp.TextContent).Text != "MCP error -32602: Tool nope not found" {
		t.Fatalf("%+v", res)
	}
}

func TestRequestLogIsDebug(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil))) // default level: info
	srv := httptest.NewServer(HTTPHandler(fakeRegistry(), mcpserver.Config{}))
	defer srv.Close()
	resp, _ := http.Get(srv.URL + "/health")
	_ = resp.Body.Close()
	if strings.Contains(buf.String(), `"msg":"http"`) {
		t.Fatalf("request line logged at info: %s", buf.String())
	}
}

func TestServeStdioCancelledReturnsNil(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ServeStdio(ctx, fakeRegistry(), time.Second); err != nil {
		t.Fatal(err)
	}
}

func names(ts []*mcp.Tool) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

// Registry order, deliberately not alphabetical: the SDK sorts by name, TypeScript did not.
func orderRegistry() *mcpserver.Registry {
	noop := func(context.Context, mcpserver.Args) (any, error) { return nil, nil }
	return mcpserver.NewRegistry(false, mcpserver.Def("k8s_cluster_health", noop),
		mcpserver.Def("prometheus_query", noop), mcpserver.Def("alertmanager_get_alerts", noop))
}

func TestToolsListInRegistryOrder(t *testing.T) {
	want := []string{"k8s_cluster_health", "prometheus_query", "alertmanager_get_alerts"}
	// in-memory = the stdio path (same server, no HTTP)
	ct, st := mcp.NewInMemoryTransports()
	if _, err := NewMCPServer(orderRegistry(), time.Second).Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil || !reflect.DeepEqual(names(res.Tools), want) {
		t.Fatalf("stdio path: %v %v", names(res.Tools), err)
	}
	// and on the HTTP wire
	srv := httptest.NewServer(HTTPHandler(orderRegistry(), mcpserver.Config{}))
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	var last int
	for _, n := range want {
		i := strings.Index(string(body), `"name":"`+n+`"`)
		if i < last {
			t.Fatalf("%s out of order on the wire: %s", n, body)
		}
		last = i
	}
}
