package loki

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

func serve(t *testing.T, routes map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RequestURI())
		body, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"nope"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func run(t *testing.T, url, name string, args mcpserver.Args) (string, error) {
	t.Helper()
	cfg := mcpserver.Config{UpstreamTimeout: 5 * time.Second, Loki: mcpserver.Upstream{URL: url}}
	for _, tl := range Tools(cfg, nil) {
		if tl.Name == name {
			v, err := tl.Handle(context.Background(), args)
			if err != nil {
				return "", err
			}
			return wire(t, v), nil
		}
	}
	t.Fatalf("no tool %s", name)
	return "", nil
}

func call(t *testing.T, url, name string, args mcpserver.Args) string {
	t.Helper()
	got, err := run(t, url, name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return got
}

func TestToolsAreTheSixCatalogTools(t *testing.T) {
	got := Tools(mcpserver.Config{}, nil)
	if len(got) != 6 {
		t.Fatalf("got %d tools", len(got))
	}
	for _, tl := range got {
		if !strings.HasPrefix(tl.Name, "loki_") || tl.Write {
			t.Errorf("%s", tl.Name)
		}
	}
}

// Expected from the TypeScript parseStreams (tsx): labels in upstream key order, ms ISO, no escaping.
const queryAnswer = `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"b":"1","a":"x > y"},"values":[["1700000000123456789","l <"],["1700000000000000000","m"]]}]}}`

func TestQueryParsesStreamsLikeTheServer(t *testing.T) {
	srv, seen := serve(t, map[string]string{"/loki/api/v1/query": queryAnswer})
	got := call(t, srv.URL, "loki_query", mcpserver.Args{"query": `{a="b"} |= "x > y"`, "time": "5"})
	want := `[{"timestamp":"2023-11-14T22:13:20.123Z","labels":{"b":"1","a":"x > y"},"line":"l <"},{"timestamp":"2023-11-14T22:13:20.000Z","labels":{"b":"1","a":"x > y"},"line":"m"}]`
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	u := (*seen)[0]
	for _, p := range []string{"limit=100", "direction=backward", "time=5", "query=%7Ba%3D%22b%22%7D"} {
		if !strings.Contains(u, p) {
			t.Errorf("request %s lacks %s", u, p)
		}
	}
	if len(*seen) != 1 {
		t.Errorf("a non-empty answer must not probe: %v", *seen)
	}
}

func TestEmptyQueryProbesNamespacesInTheSameWindow(t *testing.T) {
	srv, seen := serve(t, map[string]string{
		"/loki/api/v1/query_range":            `{"data":{"result":[]}}`,
		"/loki/api/v1/label/namespace/values": `{"status":"success","data":["monitoring","sample-apps"]}`,
	})
	got := call(t, srv.URL, "loki_query_range", mcpserver.Args{"query": `{namespace="sample-apps"} |= "panic"`, "start": "1", "end": "2"})
	if got != wantNoMatch {
		t.Errorf("got %s", got)
	}
	probe := (*seen)[1]
	if !strings.Contains(probe, "start=1") || !strings.Contains(probe, "end=2") {
		t.Errorf("probe window: %s", probe)
	}
	// An instant query has no start: the probe sends only `end` (= time).
	srv2, seen2 := serve(t, map[string]string{"/loki/api/v1/query": `{"data":{"result":[]}}`, "/loki/api/v1/label/namespace/values": `{"data":[]}`})
	if got := call(t, srv2.URL, "loki_query", mcpserver.Args{"query": "{a=\"b\"}", "time": "9"}); !strings.Contains(got, `"verdict":"pipeline_silent"`) {
		t.Errorf("got %s", got)
	}
	if p := (*seen2)[1]; strings.Contains(p, "start=") || !strings.Contains(p, "end=9") {
		t.Errorf("probe %s", p)
	}
}

// The probe is a courtesy, never a new way to fail.
func TestEmptyQueryProbeFailureReturnsPlainEmptyList(t *testing.T) {
	srv, _ := serve(t, map[string]string{"/loki/api/v1/query": `{"data":{"result":[]}}`})
	if got := call(t, srv.URL, "loki_query", mcpserver.Args{"query": "{a=\"b\"}"}); got != `[]` {
		t.Errorf("got %s", got)
	}
}

func TestMetadataToolsPassUpstreamDataThrough(t *testing.T) {
	srv, seen := serve(t, map[string]string{
		"/loki/api/v1/labels":           `{"status":"success","data":["app","namespace"]}`,
		"/loki/api/v1/label/app/values": `{"data":["a & b"]}`,
		"/loki/api/v1/series":           `{"data":[{"z":"1","a":"2"}]}`,
	})
	for _, c := range []struct {
		name string
		args mcpserver.Args
		want string
		in   string
	}{
		{"loki_get_labels", mcpserver.Args{"start": "1"}, `["app","namespace"]`, "start=1"},
		{"loki_get_label_values", mcpserver.Args{"label": "app"}, `["a & b"]`, "/label/app/values"},
		{"loki_get_streams", mcpserver.Args{"query": `{a="b"}`, "limit": float64(5)}, `[{"z":"1","a":"2"}]`, "limit=5"},
	} {
		if got := call(t, srv.URL, c.name, c.args); got != c.want {
			t.Errorf("%s: got %s", c.name, got)
		}
		if last := (*seen)[len(*seen)-1]; !strings.Contains(last, c.in) {
			t.Errorf("%s: request %s lacks %s", c.name, last, c.in)
		}
	}
}

func TestBadInputAndUpstreamErrors(t *testing.T) {
	srv, _ := serve(t, map[string]string{})
	if _, err := run(t, srv.URL, "loki_query", mcpserver.Args{"query": ""}); err == nil || !strings.Contains(err.Error(), "query: Too small") {
		t.Errorf("empty query: %v", err)
	}
	if _, err := run(t, srv.URL, "loki_get_streams", mcpserver.Args{"query": "x", "limit": float64(0)}); err == nil || !strings.Contains(err.Error(), "limit: Too small") {
		t.Errorf("limit 0: %v", err)
	}
	if _, err := run(t, srv.URL, "loki_query", mcpserver.Args{"query": "x"}); err == nil || !strings.HasPrefix(err.Error(), "Loki query failed") {
		t.Errorf("404: %v", err)
	}
	if _, err := run(t, srv.URL, "loki_get_label_values", mcpserver.Args{"label": "app"}); err == nil || !strings.HasPrefix(err.Error(), "Failed to get Loki label values for app") {
		t.Errorf("label values: %v", err)
	}
}

func TestBasicAuthWhenUsernameSet(t *testing.T) {
	var user, pass string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ = r.BasicAuth()
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	cfg := mcpserver.Config{UpstreamTimeout: time.Second, Loki: mcpserver.Upstream{URL: srv.URL, Username: "u", Password: "p"}}
	_, _ = Tools(cfg, nil)[2].Handle(context.Background(), mcpserver.Args{})
	if user != "u" || pass != "p" {
		t.Errorf("auth %q %q", user, pass)
	}
}

// Expected values are the TypeScript parseStreams (tsx) on the same input.
func TestMetricQueriesLikeTheServer(t *testing.T) {
	// range matrix: [number, string] values -> entries with 1970 timestamps, no labels.
	srv, _ := serve(t, map[string]string{"/loki/api/v1/query_range": `{"data":{"resultType":"matrix","result":[{"metric":{"a":"b"},"values":[[1700000000.5,"3"],[1700000060,"4"]]}]}}`})
	got := call(t, srv.URL, "loki_query_range", mcpserver.Args{"query": "rate({a=\"b\"}[1m])", "start": "1", "end": "2"})
	want := `[{"timestamp":"1970-01-01T00:00:01.700Z","line":"3"},{"timestamp":"1970-01-01T00:00:01.700Z","line":"4"}]`
	if got != want {
		t.Errorf("matrix: got %s\nwant %s", got, want)
	}
	// instant vector: no `values` -> TypeScript throws; never the "nothing matched" verdict.
	srv2, seen := serve(t, map[string]string{"/loki/api/v1/query": `{"data":{"resultType":"vector","result":[{"metric":{"a":"b"},"value":[1700000000.5,"3"]}]}}`})
	_, err := run(t, srv2.URL, "loki_query", mcpserver.Args{"query": "count_over_time({a=\"b\"}[1m])"})
	if err == nil || !strings.HasPrefix(err.Error(), "Loki query failed") || !strings.Contains(err.Error(), "reading 'map'") {
		t.Errorf("vector: %v", err)
	}
	if len(*seen) != 1 {
		t.Errorf("no probe expected: %v", *seen)
	}
}

func TestInvalidTimestampIsAnError(t *testing.T) {
	for _, ts := range []string{`"abc"`, `""`} {
		srv, _ := serve(t, map[string]string{"/loki/api/v1/query": `{"data":{"result":[{"stream":{},"values":[[` + ts + `,"x"]]}]}}`})
		if _, err := run(t, srv.URL, "loki_query", mcpserver.Args{"query": "x"}); err == nil || !strings.Contains(err.Error(), "Invalid time value") {
			t.Errorf("%s: %v", ts, err)
		}
	}
}

// A log line whose text is backslash-u2028 comes back whole (tsx: line "a\\u2028b").
func TestLogLineWithLiteralBackslashU2028(t *testing.T) {
	body := `{"data":{"result":[{"stream":{"a":"1"},"values":[["1700000000000000000","a\\u2028b"]]}]}}`
	srv, _ := serve(t, map[string]string{"/loki/api/v1/query": body})
	want := `[{"timestamp":"2023-11-14T22:13:20.000Z","labels":{"a":"1"},"line":"a\\u2028b"}]`
	if got := call(t, srv.URL, "loki_query", mcpserver.Args{"query": "x"}); got != want {
		t.Errorf("got %s", got)
	}
}

// tsx: parseStreams of a stream with `values: []` is [], so explained probes and answers EmptyLogs.
func TestStreamWithEmptyValuesProbesLikeTheServer(t *testing.T) {
	srv, seen := serve(t, map[string]string{
		"/loki/api/v1/query":                  `{"data":{"result":[{"stream":{"a":"1"},"values":[]}]}}`,
		"/loki/api/v1/label/namespace/values": `{"data":["monitoring"]}`,
	})
	got := call(t, srv.URL, "loki_query", mcpserver.Args{"query": `{app="x"}`})
	if !strings.Contains(got, `"noLogLines":true`) || !strings.Contains(got, `"verdict":"no_match"`) || len(*seen) != 2 {
		t.Errorf("got %s %v", got, *seen)
	}
}

func TestHugeTimestampIsInvalidTimeNotItsLiteral(t *testing.T) {
	srv, _ := serve(t, map[string]string{"/loki/api/v1/query": `{"data":{"result":[{"stream":{},"values":[["` + strings.Repeat("9", 400) + `","x"]]}]}}`})
	_, err := run(t, srv.URL, "loki_query", mcpserver.Args{"query": "x"})
	if err == nil || !strings.HasSuffix(err.Error(), "Invalid time value") || len(err.Error()) > 200 {
		t.Errorf("%v", err)
	}
}

// Loki's /index/stats body is flat (no data wrapper); TS read res.data.data and always failed.
func TestStatsReturnsFlatBody(t *testing.T) {
	srv, seen := serve(t, map[string]string{"/loki/api/v1/index/stats": `{"streams":2,"chunks":5,"entries":40,"bytes":1234}`})
	got := call(t, srv.URL, "loki_get_stats", mcpserver.Args{"query": `{a="b"}`, "end": "3"})
	if got != `{"streams":2,"chunks":5,"entries":40,"bytes":1234}` {
		t.Errorf("got %s", got)
	}
	if last := (*seen)[len(*seen)-1]; !strings.Contains(last, "end=3") {
		t.Errorf("request %s lacks end=3", last)
	}
	bad, _ := serve(t, map[string]string{"/loki/api/v1/index/stats": `not json`})
	if _, err := run(t, bad.URL, "loki_get_stats", mcpserver.Args{"query": `{a="b"}`}); err == nil || !strings.Contains(err.Error(), "Failed to get Loki stats") {
		t.Errorf("unparseable body: %v", err)
	}
}
