package api

import (
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
)

func harnessRig(t *testing.T) (*rig, *fakeTrace) {
	t.Helper()
	ft := &fakeTrace{}
	return newRig(t, func(d *Deps) { d.Trace = ft }), ft
}

func TestGetHarnessMapsTheStoreAndIsCachedForAMinute(t *testing.T) {
	r, ft := harnessRig(t)
	ft.harness = trace.Harness{Runs7: 3, Runs30: 9,
		Gates: []trace.GateRow{{Name: "log-gap", Outcome: "fired", D7: 1, D30: 4}},
		LLM:   []trace.LLMRow{{Backend: "glm", Calls: 5, P50: 120, P95: 900}}}
	code, body := r.getDev("/harness")
	if code != 200 {
		t.Fatal(code, body)
	}
	h := decode[gen.Harness](t, body)
	if h.Runs7d != 3 || h.Runs30d != 9 || len(h.Gates) != 1 || h.Gates[0] != (gen.GateRow{Name: "log-gap", Outcome: "fired", D7: 1, D30: 4}) ||
		len(h.Llm) != 1 || h.Llm[0] != (gen.LlmLatency{Backend: "glm", Calls: 5, P50Ms: 120, P95Ms: 900}) {
		t.Errorf("%+v", h)
	}
	r.getDev("/harness")
	if ft.harnessN != 1 {
		t.Errorf("read %d times inside the minute", ft.harnessN)
	}
	r.now = r.now.Add(61 * time.Second)
	r.getDev("/harness")
	if ft.harnessN != 2 {
		t.Errorf("read %d times after the minute", ft.harnessN)
	}
}

func TestGetHarnessEmptyListsAreArraysAndAFailureIs503(t *testing.T) {
	r, ft := harnessRig(t)
	ft.harness = trace.Harness{}
	if _, body := r.getDev("/harness"); !strings.Contains(body, `"gates":[]`) || !strings.Contains(body, `"llm":[]`) {
		t.Error(body)
	}
	r, ft = harnessRig(t)
	ft.errHarness = errBoom
	if code, body := r.getDev("/harness"); code != 503 || strings.Contains(body, "boom") {
		t.Error(code, body)
	}
}

func TestGetHarnessGateNameOutsideTheListIsA404WithoutAQuery(t *testing.T) {
	for _, name := range []string{"nope", "log-gap%2Fx", "..%2F..", "log-gap%00", "LOG-GAP", "%E2%80%AE", "log-gap%20"} {
		r, ft := harnessRig(t)
		code, body := r.getDev("/harness/gates/" + name)
		if code != 404 || !strings.Contains(body, "not_found") || len(ft.gateAsked) != 0 {
			t.Errorf("%s: %d %s asked=%v", name, code, body, ft.gateAsked)
		}
	}
}

func TestGetHarnessGateMapsDaysAndEvents(t *testing.T) {
	r, ft := harnessRig(t)
	at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	id := int64(12)
	ft.drill = trace.GateDrill{Daily: []trace.GateDay{{Day: "2026-12-20", Count: 2}},
		Events: []trace.GateEvent{{ThreadTs: "1.1", Outcome: "fired", Detail: "no logs", CreatedAt: at, IncidentID: &id}, {ThreadTs: "2.2", Outcome: "fired", CreatedAt: at}}}
	code, body := r.getDev("/harness/gates/log-gap")
	if code != 200 || len(ft.gateAsked) != 1 || ft.gateAsked[0] != "log-gap" {
		t.Fatal(code, body, ft.gateAsked)
	}
	g := decode[gen.HarnessGate](t, body)
	if g.Name != "log-gap" || len(g.Daily) != 1 || g.Daily[0].Count != 2 || len(g.Events) != 2 || g.Events[0].IncidentId == nil || *g.Events[0].IncidentId != 12 || g.Events[1].IncidentId != nil || g.Events[0].Detail != "no logs" {
		t.Errorf("%+v", g)
	}
	r, ft = harnessRig(t)
	ft.errHarness = errBoom
	if code, _ := r.getDev("/harness/gates/log-gap"); code != 503 {
		t.Error(code)
	}
}

func TestListReplayCandidates(t *testing.T) {
	r := newRig(t)
	at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	r.inc.cands = []incidents.ReplayCandidate{{IncidentID: 4, ThreadTs: "1.1", Alertname: "Crash", Namespace: ptr("apps"), CreatedAt: at, Confirmed: true, Gates: []string{"deadline"}}}
	code, body := r.getDev("/replay/candidates")
	if code != 200 || r.inc.candDays != 30 {
		t.Fatal(code, body, r.inc.candDays)
	}
	out := decode[struct {
		Days  int                   `json:"days"`
		Items []gen.ReplayCandidate `json:"items"`
	}](t, body)
	if out.Days != 30 || len(out.Items) != 1 || out.Items[0].IncidentId != 4 || !out.Items[0].Confirmed || out.Items[0].Namespace == nil || out.Items[0].Gates[0] != "deadline" {
		t.Errorf("%+v", out)
	}
	if _, body := r.getDev("/replay/candidates?days=7"); r.inc.candDays != 7 || !strings.Contains(body, `"days":7`) {
		t.Error(r.inc.candDays, body)
	}
	for _, bad := range []string{"0", "91", "-1", "1000000"} {
		r.inc.candDays = 0
		if code, body := r.getDev("/replay/candidates?days=" + bad); code != 422 || r.inc.candDays != 0 {
			t.Errorf("days=%q: %d %s", bad, code, body)
		}
	}
	if code, _ := r.getDev("/replay/candidates?days=x"); code != 400 || r.inc.candDays != 0 { // not a number: the generated binder
		t.Error(code)
	}
	r.inc.cands = nil
	if _, body := r.getDev("/replay/candidates"); !strings.Contains(body, `"items":[]`) {
		t.Error(body)
	}
	r.inc.failAt = "ReplayCandidates"
	if code, _ := r.getDev("/replay/candidates"); code != 503 {
		t.Error(code)
	}
}

func TestHarnessAndReplayNeedTheDeveloperRole(t *testing.T) {
	r, _ := harnessRig(t)
	for _, p := range []string{"/harness", "/harness/gates/log-gap", "/replay/candidates", "/traces/1700000000.000100"} {
		if code, _ := r.getAs("read_only", p); code != 403 {
			t.Errorf("%s: %d", p, code)
		}
	}
}
