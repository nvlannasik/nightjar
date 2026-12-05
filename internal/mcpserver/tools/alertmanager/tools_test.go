package alertmanager

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/response"
)

func alert(over string) string {
	base := `{"labels":{"alertname":"KubePodCrashLooping","namespace":"payments","severity":"critical"},` +
		`"annotations":{"summary":"pod is restarting"},"startsAt":"2026-08-16T10:00:00.000Z","fingerprint":"f1",` +
		`"status":{"state":"active","silencedBy":[],"inhibitedBy":[]}}`
	if over == "" {
		return base
	}
	return over
}

func group(alerts ...string) string {
	return `{"labels":{"alertname":"KubePodCrashLooping"},"receiver":{"name":"slack"},"alerts":[` + strings.Join(alerts, ",") + `]}`
}

func shape(t *testing.T, raw string, max int) string {
	t.Helper()
	out, err := shapeGroups([]byte(raw), max)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := response.Marshal(out)
	return string(b)
}

// ---- alertStatus ----

func TestAlertStatusLabelsRatherThanFilters(t *testing.T) {
	for in, want := range map[string]string{
		`{"state":"active","silencedBy":[],"inhibitedBy":[]}`:            "active",
		`{"state":"suppressed","silencedBy":["sil-1"],"inhibitedBy":[]}`: "silenced",
		`{"state":"suppressed","silencedBy":[],"inhibitedBy":["fp-9"]}`:  "inhibited",
		`{"state":"unprocessed"}`:                                        "unprocessed",
		`{"state":"somethingNew"}`:                                       "somethingNew",
		`{}`:                                                             "unknown",
		``:                                                               "unknown",
	} {
		if got := alertStatus([]byte(in)); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
}

// ---- shapeGroups ----

func TestShapeGroupsKeepsGroupingAndRCAFields(t *testing.T) {
	got := shape(t, "["+group(alert(""))+"]", maxDetailAlerts)
	want := `{"summary":{"groups":1,"alerts":1,"byStatus":{"active":1},"bySeverity":{"critical":1}},` +
		`"groups":[{"groupLabels":{"alertname":"KubePodCrashLooping"},"receiver":"slack","alerts":[` +
		`{"name":"KubePodCrashLooping","status":"active","severity":"critical","summary":"pod is restarting",` +
		`"startsAt":"2026-08-16T10:00:00.000Z","labels":{"alertname":"KubePodCrashLooping","namespace":"payments","severity":"critical"},"fingerprint":"f1"}]}]}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestSilencedAlertIsReturnedLabelledAndNamesTheSilence(t *testing.T) {
	a := strings.Replace(alert(""), `"silencedBy":[]`, `"silencedBy":["sil-42"]`, 1)
	a = strings.Replace(a, `"state":"active"`, `"state":"suppressed"`, 1)
	got := shape(t, "["+group(a)+"]", maxDetailAlerts)
	if !strings.Contains(got, `"status":"silenced"`) || !strings.HasSuffix(got, `"fingerprint":"f1","silencedBy":["sil-42"]}]}]}`) ||
		!strings.Contains(got, `"byStatus":{"silenced":1}`) {
		t.Errorf("got %s", got)
	}
}

func TestSilencedByOnlyWhenItExplainsTheStatus(t *testing.T) {
	if got := shape(t, "["+group(alert(""))+"]", maxDetailAlerts); strings.Contains(got, "silencedBy") {
		t.Errorf("got %s", got)
	}
}

func TestSummaryCountsByStatusAndSeverityOverEveryGroup(t *testing.T) {
	mk := func(fp, sev, status string) string {
		return fmt.Sprintf(`{"labels":{"alertname":"X","severity":"%s"},"fingerprint":"%s","status":%s}`, sev, fp, status)
	}
	raw := "[" + group(
		strings.Replace(alert(""), `"f1"`, `"a"`, 1),
		mk("b", "warning", `{"state":"active"}`)) + "," +
		group(mk("c", "warning", `{"silencedBy":["s"]}`)) + "]"
	got := shape(t, raw, maxDetailAlerts)
	if !strings.HasPrefix(got, `{"summary":{"groups":2,"alerts":3,"byStatus":{"active":2,"silenced":1},"bySeverity":{"critical":1,"warning":2}}`) {
		t.Errorf("got %s", got)
	}
}

func TestAlertWithNoSeverityIsCountedNotDropped(t *testing.T) {
	got := shape(t, `[`+group(`{"labels":{"alertname":"NodeDown"},"status":{"state":"active"}}`)+`]`, maxDetailAlerts)
	if !strings.Contains(got, `"alerts":1`) || !strings.Contains(got, `"bySeverity":{"none":1}`) {
		t.Errorf("got %s", got)
	}
}

func TestSummaryDedupsAnAlertInMoreThanOneGroup(t *testing.T) {
	g2 := strings.Replace(group(strings.Replace(alert(""), `"f1"`, `"same"`, 1)), `"slack"`, `"pagerduty"`, 1)
	g1 := group(strings.Replace(alert(""), `"f1"`, `"same"`, 1))
	got := shape(t, "["+g1+","+g2+"]", maxDetailAlerts)
	if !strings.HasPrefix(got, `{"summary":{"groups":2,"alerts":1,"byStatus":{"active":1}`) || strings.Count(got, `"receiver"`) != 2 {
		t.Errorf("both routes stay visible: %s", got)
	}
}

func TestCappingDetailNeverCapsCountsAndOmissionIsStated(t *testing.T) {
	var many []string
	for i := 0; i < 10; i++ {
		many = append(many, strings.Replace(alert(""), `"f1"`, fmt.Sprintf(`"f%d"`, i), 1))
	}
	got := shape(t, "["+group(many...)+"]", 4)
	if !strings.Contains(got, `"alerts":10,"byStatus":{"active":10}`) || strings.Count(got, `"fingerprint"`) != 4 || !strings.HasSuffix(got, `,"omitted":6}`) {
		t.Errorf("got %s", got)
	}
}

func TestCapIsABudgetAcrossGroupsAndOmittedAbsentWhenNothingDropped(t *testing.T) {
	a := func(fp string) string { return strings.Replace(alert(""), `"f1"`, `"`+fp+`"`, 1) }
	got := shape(t, "["+group(a("a"), a("b"))+","+group(a("c"))+"]", 2)
	if strings.Count(got, `"groupLabels"`) != 1 || strings.Count(got, `"fingerprint"`) != 2 || !strings.HasSuffix(got, `,"omitted":1}`) {
		t.Errorf("a group with no budget is dropped whole: %s", got)
	}
	if small := shape(t, "["+group(alert(""))+"]", maxDetailAlerts); strings.Contains(small, "omitted") {
		t.Errorf("got %s", small)
	}
	if maxDetailAlerts != 60 {
		t.Error("cap changed")
	}
}

func TestJunkFromUpstreamShapesIntoAnEmptyAnswer(t *testing.T) {
	const empty = `{"summary":{"groups":0,"alerts":0,"byStatus":{},"bySeverity":{}},"groups":[]}`
	for _, junk := range []string{`null`, `{}`, `""`, `7`} {
		if got := shape(t, junk, maxDetailAlerts); got != empty {
			t.Errorf("%s: got %s", junk, got)
		}
	}
	if got := shape(t, `[null]`, maxDetailAlerts); got != empty {
		t.Errorf("[null]: %s", got)
	}
	got := shape(t, `[{"alerts":"nope"}]`, maxDetailAlerts)
	if got != `{"summary":{"groups":1,"alerts":0,"byStatus":{},"bySeverity":{}},"groups":[{"groupLabels":{},"alerts":[]}]}` {
		t.Errorf("alerts nope: %s", got)
	}
	if got := shape(t, `[{"alerts":[{}]}]`, maxDetailAlerts); !strings.Contains(got, `"alerts":1,`) {
		t.Errorf("a label-less alert still counts: %s", got)
	}
}

// ---- the tool over HTTP ----

func TestGetAlertsSendsExplicitFlagsAndRepeatedFilter(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		_, _ = w.Write([]byte("[" + group(alert("")) + "]"))
	}))
	defer srv.Close()
	tools := Tools(mcpserver.Config{UpstreamTimeout: time.Second, Alertmanager: mcpserver.Upstream{URL: srv.URL}}, nil)
	if len(tools) != 1 || tools[0].Name != "alertmanager_get_alerts" {
		t.Fatalf("tools: %+v", tools)
	}
	v, err := tools[0].Handle(context.Background(), mcpserver.Args{"filter": []any{`namespace="payments"`, `severity=~"a|b"`}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := response.Marshal(v)
	if !strings.HasPrefix(string(b), `{"summary":{"groups":1`) {
		t.Errorf("got %s", b)
	}
	for _, want := range []string{"active=true", "silenced=true", "inhibited=true", "filter=namespace%3D%22payments%22", "filter=severity%3D~%22a%7Cb%22"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q lacks %s", query, want)
		}
	}
}

func TestGetAlertsUpstreamErrorText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"message":"boom"}`))
	}))
	defer srv.Close()
	tl := Tools(mcpserver.Config{UpstreamTimeout: time.Second, Alertmanager: mcpserver.Upstream{URL: srv.URL}}, nil)[0]
	_, err := tl.Handle(context.Background(), mcpserver.Args{})
	if err == nil || err.Error() != "Failed to get Alertmanager alerts: 500 boom" {
		t.Errorf("got %v", err)
	}
}
