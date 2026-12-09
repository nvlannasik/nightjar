package cluster

import (
	"encoding/json"
	"os"
	"testing"
)

func P(q string) string { return ScopeQuery(q, "stg", "promql") }
func L(q string) string { return ScopeQuery(q, "stg", "logql") }

func TestScope(t *testing.T) {
	for _, c := range [][2]string{
		{"up", `up{cluster="stg"}`},
		{`up{job="x"}`, `up{cluster="stg", job="x"}`},
		{`{__name__=~"fluentbit_.*", pod=~"fluentbit-.*"}`, `{cluster="stg", __name__=~"fluentbit_.*", pod=~"fluentbit-.*"}`},
		{"count(up) or count(up == 1)", `count(up{cluster="stg"}) or count(up{cluster="stg"} == 1)`},
		{`sum by (pod) (rate(fluentbit_output_proc_records_total{pod=~"fluentbit-.*"}[5m]))`, `sum by (pod) (rate(fluentbit_output_proc_records_total{cluster="stg", pod=~"fluentbit-.*"}[5m]))`},
		{"histogram_quantile(0.99, sum(rate(http_bucket[5m])) by (le, route))", `histogram_quantile(0.99, sum(rate(http_bucket{cluster="stg"}[5m])) by (le, route))`},
		{"a / on(pod) group_left(node) b", `a{cluster="stg"} / on(pod) group_left(node) b{cluster="stg"}`},
		{"a * on(pod) group_left b", `a{cluster="stg"} * on(pod) group_left b{cluster="stg"}`},
		{"rate(x[5m] offset 1h) > bool 1e3", `rate(x{cluster="stg"}[5m] offset 1h) > bool 1e3`},
		{"max_over_time(rate(x[1m])[1h:5m])", `max_over_time(rate(x{cluster="stg"}[1m])[1h:5m])`},
		{"ns:requests:rate5m", `ns:requests:rate5m{cluster="stg"}`},
		{`label_replace(up, "dst", "$1", "src", "(.*){2}")`, `label_replace(up{cluster="stg"}, "dst", "$1", "src", "(.*){2}")`},
		{`up{pod=~"a{2}"}`, `up{cluster="stg", pod=~"a{2}"}`},
		{`up{cluster="dev"}`, `up{cluster="dev"}`},
		{`up{job="x", cluster=~"dev|stg"}`, `up{job="x", cluster=~"dev|stg"}`},
		{`up{job="cluster=x"}`, `up{cluster="stg", job="cluster=x"}`},
		{"time() - 5", "time() - 5"},
		{`up{`, `up{`}, // malformed: as written
	} {
		if got := P(c[0]); got != c[1] {
			t.Errorf("promql %q\n got %q\nwant %q", c[0], got, c[1])
		}
	}
}

func TestScopeLogQL(t *testing.T) {
	for _, c := range [][2]string{
		{`{app="nginx"} |= "error"`, `{cluster="stg", app="nginx"} |= "error"`},
		{`sum by (level) (count_over_time({namespace="default"} | json | level="error" [5m]))`, `sum by (level) (count_over_time({cluster="stg", namespace="default"} | json | level="error" [5m]))`},
		{"{app=\"x\"} | line_format \"{{.msg}}\" | label_format a=`{{.b}}`", "{cluster=\"stg\", app=\"x\"} | line_format \"{{.msg}}\" | label_format a=`{{.b}}`"},
		{`{cluster="stg", app="x"}`, `{cluster="stg", app="x"}`},
	} {
		if got := L(c[0]); got != c[1] {
			t.Errorf("logql %q\n got %q\nwant %q", c[0], got, c[1])
		}
	}
}

func TestQueryLanguage(t *testing.T) {
	for tool, want := range map[string]string{"prometheus_query_range": "promql", "prometheus_query": "promql", "loki_get_streams": "logql", "loki_query": "logql",
		"prometheus_get_rules": "", "loki_get_label_values": ""} {
		if got := QueryLanguage(tool); got != want {
			t.Errorf("%s: %q", tool, got)
		}
	}
}

// The corpus: every PromQL/LogQL query in the TS prompts and scope.test.ts, with the TS scopeQuery's
// answer (testdata/scope_corpus.json, generated once with a scratch tsx script). Go must equal TS.
func TestScopeParityWithTS(t *testing.T) {
	raw, err := os.ReadFile("testdata/scope_corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus []struct{ Query, Cluster, Lang, Want string }
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus) < 300 {
		t.Fatalf("corpus shrank: %d", len(corpus))
	}
	for _, c := range corpus {
		if got := ScopeQuery(c.Query, c.Cluster, c.Lang); got != c.Want {
			t.Errorf("%s %s %q\n got %q\nwant %q", c.Lang, c.Cluster, c.Query, got, c.Want)
		}
	}
}
