package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

// getDev is a GET as a developer, the role these pages need.
func (r *rig) getDev(path string) (int, string) {
	r.t.Helper()
	tok, _ := r.signIn("dev"+time.Now().Format("150405.000000000"), "developer")
	rec := r.do(req{method: "GET", path: "/api/v1" + path, token: tok})
	return rec.Code, rec.Body.String()
}

func TestListMemoryKeysMapsRowsAndFilters(t *testing.T) {
	r := newRig(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r.inc.keyPage = incidents.KeyPage{Total: 12, HasMore: true, Rows: []incidents.KeyRow{
		{Alertname: "Crash", Namespace: ptr("apps"), RCAs: 3, Learned: 1, Remediations: 2, Recovered: 1, Worse: 0, LastSeen: at},
		{Alertname: "Down", RCAs: 1, LastSeen: at}}}
	code, body := r.getDev("/memory/alerts?alertname=Crash&namespace=apps&page=2")
	if code != 200 {
		t.Fatal(code, body)
	}
	var out struct {
		Items   []gen.MemoryKey `json:"items"`
		Total   int             `json:"total"`
		HasMore bool            `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 12 || !out.HasMore || len(out.Items) != 2 || out.Items[0].Learned != 1 || out.Items[1].Namespace != nil || !out.Items[0].LastSeen.Equal(at) {
		t.Errorf("%+v", out)
	}
	if !strings.Contains(body, `"namespace":null`) {
		t.Errorf("the NULL namespace is null, not absent: %s", body)
	}
	f := r.inc.keyF
	if f.Page != 2 || *f.Alertname != "Crash" || *f.Namespace != "apps" {
		t.Errorf("filter: %+v", f)
	}
}

func TestListMemoryKeysValidatesAndSaysAFailure(t *testing.T) {
	r := newRig(t)
	for _, q := range []string{"page=0", "page=1000001", "alertname=a%00b", "namespace=%ff", "alertname=" + strings.Repeat("a", 257)} {
		if code, body := r.getDev("/memory/alerts?" + q); code != 422 || !strings.Contains(body, `"invalid_filter"`) {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	if code, body := r.getDev("/memory/alerts"); code != 200 || !strings.Contains(body, `"items":[]`) {
		t.Errorf("an empty page is [], never null: %d %s", code, body)
	}
	r.inc.failAt = "MemoryKeys"
	if code, _ := r.getDev("/memory/alerts"); code != 503 {
		t.Errorf("a failed read is %d", code)
	}
}

func keyURL(name string, ns *string) string {
	q := url.Values{"name": {name}}
	if ns != nil {
		q.Set("ns", *ns)
	}
	return "/memory/alerts/key?" + q.Encode()
}

func TestGetMemoryKeyNoNsIsTheNullKeyAndRecallGetsNoNamespaceLabel(t *testing.T) {
	var gotLabels map[string]string
	r := newRig(t, func(d *Deps) {
		d.Names = &fakeNames{names: map[string]string{"U1": "Rina"}}
		d.Recall = func(_ context.Context, l map[string]string) (string, string, error) {
			gotLabels = l
			return "incident text", "remediation text", nil
		}
	})
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r.inc.keyDetail = incidents.KeyDetail{
		Learned:      []incidents.LearnedRow{{IncidentID: 5, SlackUser: ptr("U1"), ConfirmedRootCause: ptr("cfg"), CreatedAt: at}, {IncidentID: 6, SlackUser: ptr("U2"), CreatedAt: at}, {IncidentID: 7, CreatedAt: at}},
		RCAs:         []incidents.RCARow{{IncidentID: 5, CreatedAt: at, Severity: ptr("critical")}},
		Remediations: []incidents.KeyRemediation{{IncidentID: 5, Summary: "restart", Status: "failed", Verdict: ptr("worse"), CreatedAt: at}}}
	code, body := r.getDev(keyURL("Crash", nil))
	if code != 200 {
		t.Fatal(code, body)
	}
	if r.inc.gotNs != nil || r.inc.gotKey != "Crash" {
		t.Errorf("store asked for %q %v", r.inc.gotKey, r.inc.gotNs)
	}
	if _, has := gotLabels["namespace"]; has || gotLabels["alertname"] != "Crash" {
		t.Errorf("the NULL key's labels hold no namespace at all: %v", gotLabels)
	}
	var d gen.MemoryKeyDetail
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatal(err)
	}
	if d.Namespace != nil || d.Recall == nil || d.Recall.Incidents != "incident text" || d.Recall.Remediations != "remediation text" {
		t.Errorf("%+v", d)
	}
	by := func(i int) *gen.Person { return d.Learned[i].By }
	if by(0) == nil || by(0).Id != "U1" || *by(0).Name != "Rina" || by(1).Name != nil || by(1).Id != "U2" || by(2) != nil {
		t.Errorf("by: %+v %+v %+v", by(0), by(1), by(2))
	}
	if len(d.Rcas) != 1 || len(d.Remediations) != 1 || *d.Remediations[0].Verdict != "worse" {
		t.Errorf("%+v", d)
	}
}

func TestGetMemoryKeyWithANamespace(t *testing.T) {
	var gotLabels map[string]string
	r := newRig(t, func(d *Deps) {
		d.Recall = func(_ context.Context, l map[string]string) (string, string, error) {
			gotLabels = l
			return "", "", nil
		}
	})
	if code, body := r.getDev(keyURL("Crash", ptr("apps"))); code != 200 {
		t.Fatal(code, body)
	}
	if *r.inc.gotNs != "apps" || gotLabels["namespace"] != "apps" {
		t.Errorf("%v %v", r.inc.gotNs, gotLabels)
	}
}

func TestGetMemoryKeyValidatesBeforeAnyRead(t *testing.T) {
	r := newRig(t, func(d *Deps) {
		d.Recall = func(context.Context, map[string]string) (string, string, error) {
			t.Error("recall ran")
			return "", "", nil
		}
	})
	for name, u := range map[string]string{
		"empty ns":      keyURL("Crash", ptr("")),
		"long name":     keyURL(strings.Repeat("a", 201), nil),
		"empty name":    keyURL("", nil),
		"long ns":       keyURL("Crash", ptr(strings.Repeat("n", 201))),
		"nul in name":   "/memory/alerts/key?name=a%00b",
		"invalid utf-8": "/memory/alerts/key?name=%ff",
	} {
		if code, body := r.getDev(u); code != 422 || !strings.Contains(body, `"invalid_filter"`) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if r.inc.keyAsked != 0 {
		t.Error("an invalid request reached the store")
	}
	if code, _ := newRig(t).getDev(keyURL(strings.Repeat("a", 200), nil)); code != 200 {
		t.Errorf("200 bytes is allowed: %d", code)
	}
}

func TestGetMemoryKeyWhenRecallCannotBeReadItIsNullAndTheRestAnswers(t *testing.T) {
	for name, recall := range map[string]RecallReader{
		"fails": func(context.Context, map[string]string) (string, string, error) {
			return "partial", "", errors.New("db down")
		},
		"none": nil,
	} {
		r := newRig(t, func(d *Deps) { d.Recall = recall })
		r.inc.keyDetail = incidents.KeyDetail{RCAs: []incidents.RCARow{{IncidentID: 1}}}
		code, body := r.getDev(keyURL("Crash", nil))
		if code != 200 || !strings.Contains(body, `"recall":null`) || !strings.Contains(body, `"incident_id":1`) {
			t.Errorf("%s: %d %s", name, code, body)
		}
		if strings.Contains(body, "partial") || strings.Contains(body, "db down") {
			t.Errorf("%s: nothing of a failed recall is shown: %s", name, body)
		}
	}
}

func TestGetMemoryKeyStoreFailureIs503(t *testing.T) {
	r := newRig(t)
	r.inc.failAt = "MemoryKey"
	if code, _ := r.getDev(keyURL("Crash", nil)); code != 503 {
		t.Errorf("%d", code)
	}
}

func TestTheNineOperationsOfLaterTasksAnswer501AndPeopleIsAdminOnly(t *testing.T) {
	r := newRig(t)
	for _, p := range []string{"/agent/context", "/agent/prompt", "/agent/skills/x", "/harness", "/harness/gates/x", "/traces/1.1", "/replay/candidates", "/bench/history"} {
		if code, body := r.getDev(p); code != 501 || !strings.Contains(body, `"not_implemented"`) {
			t.Errorf("%s: %d %s", p, code, body)
		}
	}
	if code, _ := r.getDev("/people"); code != 403 {
		t.Errorf("people for a developer: %d", code)
	}
	tok, _ := r.signIn("boss", "admin")
	if rec := r.do(req{method: "GET", path: "/api/v1/people", token: tok}); rec.Code != 501 {
		t.Errorf("people for an admin: %d", rec.Code)
	}
	tok, _ = r.signIn("viewer", "read_only")
	for _, p := range []string{"/memory/alerts", "/memory/alerts/key?name=a", "/memory/threads", "/memory/threads/1.1", "/harness"} {
		if rec := r.do(req{method: "GET", path: "/api/v1" + p, token: tok}); rec.Code != 403 {
			t.Errorf("%s as read_only: %d", p, rec.Code)
		}
	}
}
