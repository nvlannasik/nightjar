package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

func (r *rig) get(path string) (int, string) {
	r.t.Helper()
	tok, _ := r.signIn("reader"+strconv.Itoa(len(r.users.byID)), "read_only")
	rec := r.do(req{method: "GET", path: "/api/v1" + path, token: tok})
	return rec.Code, rec.Body.String()
}

func TestListIncidentsValidates(t *testing.T) {
	r := newRig(t)
	for _, q := range []string{
		"page=0", "page=1000001", "page=-1", "state=x", "verdict=x", "cluster=A%20b", "cluster=-a",
		"alertname=a%00b", "namespace=%ff", "severity=" + strings.Repeat("a", 257),
	} {
		code, body := r.get("/incidents?" + q)
		if code != 422 || !strings.Contains(body, `"invalid_filter"`) {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	if r.inc.gotF.Page != 0 {
		t.Error("an invalid request reached the store")
	}
}

func TestListIncidentsMapsFilters(t *testing.T) {
	r := newRig(t)
	if c, b := r.get("/incidents"); c != 200 {
		t.Fatal(c, b)
	}
	f := r.inc.gotF
	if f.From != nil || f.To != nil || f.Alertname != nil || f.Namespace != nil || f.Severity != nil || f.Verdict != nil ||
		f.Cluster != nil || f.State != nil || f.Page != 1 {
		t.Errorf("defaults: %+v", f)
	}
	q := "from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00%2B07:00&alertname=A&namespace=n&severity=unknown&state=open&verdict=worse&cluster=stg&page=3"
	if c, b := r.get("/incidents?" + q); c != 200 {
		t.Fatal(c, b)
	}
	f = r.inc.gotF
	if !f.From.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !f.To.Equal(time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)) ||
		*f.Alertname != "A" || *f.Namespace != "n" || *f.Severity != "unknown" || *f.State != "open" || *f.Verdict != "worse" ||
		*f.Cluster != "stg" || f.Page != 3 {
		t.Errorf("mapped: %+v", f)
	}
	r.get("/incidents?state=resolved")
	if *r.inc.gotF.State != "resolved" {
		t.Error("state=resolved")
	}
	r.get("/incidents?state=needs_you")
	if *r.inc.gotF.State != "needs_you" {
		t.Error("state=needs_you")
	}
}

func TestListIncidentsShape(t *testing.T) {
	r := newRig(t)
	_, body := r.get("/incidents")
	for _, want := range []string{`"items":[]`, `"clusters":[]`, `"total":0`, `"has_more":false`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing from %s", want, body)
		}
	}
	r = newRig(t, func(d *Deps) { d.Clusters = []string{"dev", "stg"} })
	sev := "critical"
	r.inc.page = incidents.Page{Total: 1, HasMore: true, Rows: []incidents.Row{{ID: 7, Alertname: "A", Severity: &sev, CreatedAt: time.Unix(1, 0).UTC()}}}
	_, body = r.get("/incidents")
	var got struct {
		Items    []map[string]any `json:"items"`
		Clusters []string         `json:"clusters"`
		HasMore  bool             `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got.Items) != 1 || !got.HasMore || strings.Join(got.Clusters, ",") != "dev,stg" {
		t.Fatalf("%s (%v)", body, err)
	}
	if v, ok := got.Items[0]["namespace"]; !ok || v != nil {
		t.Errorf("an absent value is an explicit null: %v", got.Items[0])
	}
	if v, ok := got.Items[0]["fired_at"]; !ok || v != nil {
		t.Errorf("fired_at is present, null when not recorded: %v", got.Items[0])
	}
	at := time.Unix(0, 0).UTC()
	r.inc.page.Rows[0].AlertStartedAt = &at
	_, body = r.get("/incidents")
	if !strings.Contains(body, `"fired_at":"1970-01-01T00:00:00Z"`) || !strings.Contains(body, `"created_at":"1970-01-01T00:00:01Z"`) {
		t.Errorf("fired_at is the alert's start, created_at the store's: %s", body)
	}
}

func TestOpenCountCached(t *testing.T) {
	r := newRig(t)
	r.inc.open = 4
	if _, b := r.get("/incidents/open-count"); !strings.Contains(b, `"count":4`) {
		t.Fatal(b)
	}
	r.inc.open = 9
	r.now = r.now.Add(59 * time.Second)
	if _, b := r.get("/incidents/open-count"); !strings.Contains(b, `"count":4`) || r.inc.loads != 1 {
		t.Fatalf("inside 60 s: %s, %d loads", b, r.inc.loads)
	}
	r.now = r.now.Add(2 * time.Second)
	if _, b := r.get("/incidents/open-count"); !strings.Contains(b, `"count":9`) || r.inc.loads != 2 {
		t.Fatalf("past 60 s: %s, %d loads", b, r.inc.loads)
	}
	r.inc.loadErr = errors.New("down")
	r.now = r.now.Add(2 * time.Minute)
	if c, _ := r.get("/incidents/open-count"); c != 503 {
		t.Fatal(c)
	}
	r.inc.loadErr = nil
	if c, _ := r.get("/incidents/open-count"); c != 200 || r.inc.loads != 4 {
		t.Fatalf("a failure is not cached: %d, %d loads", c, r.inc.loads)
	}
}

func TestStoreFailureIs503(t *testing.T) {
	var logs bytes.Buffer
	r := newRig(t, func(d *Deps) { d.Log = slog.New(slog.NewJSONHandler(&logs, nil)) })
	r.inc.err = errors.New("pq: password authentication failed for user secret_db_user")
	code, body := r.get("/incidents")
	if code != 503 || !strings.Contains(body, `"unavailable"`) || strings.Contains(body, "secret_db_user") || strings.Contains(body, "pq") {
		t.Fatalf("%d %s", code, body)
	}
	if n := strings.Count(logs.String(), "list incidents"); n != 1 {
		t.Errorf("logged %d times: %s", n, logs.String())
	}
}

func TestOpenCountRouteBeforeID(t *testing.T) {
	if op, _ := resolve("GET", "/incidents/open-count"); op != "countOpenIncidents" {
		t.Fatal(op)
	}
	if op, _ := resolve("GET", "/incidents/12"); op != "getIncident" {
		t.Fatal(op)
	}
}

func TestListIncidentsQ(t *testing.T) {
	r := newRig(t)
	if c, b := r.get("/incidents?q=100%25+disk"); c != 200 || r.inc.gotF.Q == nil || *r.inc.gotF.Q != "100% disk" {
		t.Fatal(c, b, r.inc.gotF.Q)
	}
	if c, _ := r.get("/incidents?q=" + strings.Repeat("%C3%A9", 100)); c != 200 {
		t.Errorf("100 characters of two bytes each: %d", c)
	}
	for name, q := range map[string]string{"101 characters": strings.Repeat("a", 101), "NUL": "a%00b", "not UTF-8": "%FF"} {
		if c, b := r.get("/incidents?q=" + q); c != 422 || !strings.Contains(b, "invalid_filter") {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
}

func TestListIncidentsCauseFilterAndRowShape(t *testing.T) {
	r := newRig(t)
	for _, q := range []string{"cause=0", "cause=-3"} {
		if code, body := r.get("/incidents?" + q); code != 422 || !strings.Contains(body, `"invalid_filter"`) {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	for _, q := range []string{"cause=abc", "cause=1.5", "cause=99999999999999999999"} { // not an integer: the binding's 400, as page=abc
		if code, _ := r.get("/incidents?" + q); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
	if r.inc.gotF.Page != 0 {
		t.Error("an invalid cause reached the store")
	}
	hl := "orders-api runs out of memory"
	r.inc.page = incidents.Page{Total: 1, Rows: []incidents.Row{{ID: 7, Alertname: "A", Headline: &hl, Cause: &incidents.CauseRef{ID: 4, Label: "memory"}}}}
	code, body := r.get("/incidents?cause=4")
	if code != 200 || r.inc.gotF.Cause == nil || *r.inc.gotF.Cause != 4 {
		t.Fatalf("%d %s %+v", code, body, r.inc.gotF)
	}
	if !strings.Contains(body, `"headline":"orders-api runs out of memory"`) || !strings.Contains(body, `"cause":{"id":4,"label":"memory"}`) {
		t.Errorf("row: %s", body)
	}
	r.inc.page.Rows[0].Headline, r.inc.page.Rows[0].Cause = nil, nil
	if _, body = r.get("/incidents"); !strings.Contains(body, `"headline":null`) || !strings.Contains(body, `"cause":null`) {
		t.Errorf("both present and null: %s", body)
	}
}
