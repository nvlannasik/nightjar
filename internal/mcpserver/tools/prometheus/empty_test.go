package prometheus

import (
	"slices"
	"strings"
	"testing"
)

var known = []string{
	"http_server_requests_total",
	"http_client_requests_total",
	"http_server_request_duration_seconds_bucket",
	"kube_pod_status_phase",
	"up",
}

// Ports src/utils/prometheus/index.test.ts case for case.
func TestUnknownMetricIsNamedWithNearMiss(t *testing.T) {
	r := explainEmptyVector(`sum by (service) (rate(http_requests_total{service="orders-api"}[5m]))`, known)
	if r == nil || r.EmptyResult != "unknown_metric" || !slices.Equal(r.UnknownMetrics, []string{"http_requests_total"}) ||
		!slices.Contains(r.DidYouMean, "http_server_requests_total") || !strings.Contains(r.Note, "NAME is wrong") {
		t.Errorf("got %+v", r)
	}
}

func TestEveryMetricExistsNoComparison(t *testing.T) {
	r := explainEmptyVector(`rate(http_server_requests_total{service="nope"}[5m])`, known)
	if r == nil || r.EmptyResult != "no_series_match" || !strings.Contains(r.Note, "label values") {
		t.Errorf("got %+v", r)
	}
}

func TestComparisonOutsideBracesMakesEmptyAnAnswer(t *testing.T) {
	r := explainEmptyVector(`sum(rate(http_server_requests_total{status=~"5.."}[5m])) > 0.5`, known)
	if r == nil || r.EmptyResult != "no_series_match" || !strings.Contains(r.Note, "can itself be the answer") {
		t.Errorf("got %+v", r)
	}
}

func TestMatcherOperatorsInsideBracesAreNotAThreshold(t *testing.T) {
	r := explainEmptyVector(`kube_pod_status_phase{phase!="Running",namespace=~"bench-.*"}`, known)
	if r == nil || strings.Contains(r.Note, "threshold") {
		t.Errorf("got %+v", r)
	}
}

func TestOnlyNameBeforeBraceOrBracketIsAMetric(t *testing.T) {
	got := metricsInQuery(`sum by (namespace) (rate(http_server_requests_total{job="x"}[5m]))`)
	if !slices.Equal(got, []string{"http_server_requests_total"}) {
		t.Errorf("got %v", got)
	}
	if explainEmptyVector("up == 0", known) != nil {
		t.Error("a bare selector is invisible: no note")
	}
}

func TestBareRangeSelectorIsAMetricToo(t *testing.T) {
	q := "sum(rate(http_server_requests_total[5m])) > 1e9"
	if got := metricsInQuery(q); !slices.Equal(got, []string{"http_server_requests_total"}) {
		t.Errorf("got %v", got)
	}
	r := explainEmptyVector(q, known)
	if r == nil || r.EmptyResult != "no_series_match" || !strings.Contains(r.Note, "can itself be the answer") {
		t.Errorf("got %+v", r)
	}
	if r := explainEmptyVector("rate(http_requests_total[5m])", known); r == nil || r.EmptyResult != "unknown_metric" {
		t.Errorf("got %+v", r)
	}
}

func TestFutureTimeNote(t *testing.T) {
	const nowMs = 1790690731_000
	if n := futureTimeNote("1790694203", nowMs); !strings.Contains(n, "58 min in the future") || !strings.Contains(n, "evaluated at now") {
		t.Errorf("unix: %q", n)
	}
	if n := futureTimeNote("2026-09-29T15:03:23Z", nowMs); !strings.Contains(n, "min in the future") {
		t.Errorf("rfc3339: %q", n)
	}
	for _, c := range []string{"1790690731", "1790690761.5", "1790687131", "not a time"} {
		if n := futureTimeNote(c, nowMs); n != "" {
			t.Errorf("%q must not be flagged, got %q", c, n)
		}
	}
}
