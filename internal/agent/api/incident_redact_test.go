package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/remediation"
)

const leakyURL = `Post "HTTP://h.example/mcp?token=tok-9f3": EOF`

func TestStoredChangeDiffsHideSecretValuesAndFailedTextLosesItsURLQuery(t *testing.T) {
	fx := newIncRig(t)
	fx.inc.detail.Changes = json.RawMessage(`{"changes":[{"at":"2026-12-01T00:00:00Z","kind":"spec-change","workload":"Deployment/x","diff":[
	 {"field":"api.env.DB_PASSWORD","from":"hunter2","to":"hunter3"},
	 {"field":"api.env.DB_TOKEN","from":"secret:db/old","to":"secret:db/new"},
	 {"field":"api.env.URL","from":"postgres://u:pw@h/db","to":"(none)"},
	 {"field":"api.args","from":"[\"--password=x\",\"--port=1\"]","to":"[\"--password\",\"y\"]"},
	 {"field":"api.image","from":"a:1","to":"a:2"}]}],"unread":["` + strings.ReplaceAll(leakyURL, `"`, `\"`) + `"]}`)
	c := fx.detail(t).Changes
	var got []string
	for _, d := range c.Changes[0].Diff {
		got = append(got, d.From+" > "+d.To)
	}
	want := []string{"(hidden) > (hidden)", "secret:db/old > secret:db/new", "postgres://u:[REDACTED]@h/db > (none)",
		`["--password=(hidden)","--port=1"] > ["--password","(hidden)"]`, "a:1 > a:2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("%q", got)
	}
	if u := c.Unread[0]; strings.Contains(u, "tok-9f3") || !strings.Contains(u, "http://h.example/mcp") {
		t.Errorf("unread: %q", u)
	}
}

func TestARemediationResultLosesItsURLQuery(t *testing.T) {
	fx := newIncRig(t)
	r := leakyURL
	fx.rem.recs = []remediation.Record{{ID: 1, Action: "k8s_scale", Status: "failed", Result: &r}}
	if got := *fx.detail(t).Remediations[0].Result; strings.Contains(got, "tok-9f3") {
		t.Errorf("result: %q", got)
	}
}

func TestAModelUnknownLosesItsURLQuery(t *testing.T) {
	m := sampleModel()
	m.Unknowns = []string{leakyURL}
	_, body := modelRig(t, &modelFake{model: m}).get("/clusters/stg/model")
	if strings.Contains(body, "tok-9f3") {
		t.Errorf("%s", body)
	}
}

// The contract documents 400 for a query value that is not of its type, on every operation with a query.
func TestAMalformedQueryValueIs400(t *testing.T) {
	fx := newIncRig(t)
	for _, p := range []string{"/incidents?page=abc", "/memory/alerts?page=1.5", "/replay/candidates?days=x"} {
		if code, body := fx.getAs("developer", p); code != 400 {
			t.Errorf("%s: %d %s", p, code, body)
		}
	}
}

// A revert card stored before the rule can hold a secret's old value in applyExpect (and a change's sides); none of
// it leaves the API whole, and the stored params are not touched.
func TestRemediationParamsHideStoredSecrets(t *testing.T) {
	fx := newIncRig(t)
	params := map[string]any{"summary": "s", "applyExpect": map[string]any{"fields": []any{
		map[string]any{"field": "api.env.DB_PASSWORD", "value": "hunter2"},
		map[string]any{"field": "api.image", "value": "a:1"}}},
		"changes": []any{map[string]any{"field": "api.env.DB_PASSWORD", "from": "hunter2", "to": "hunter3"}}}
	fx.rem.recs = []remediation.Record{{ID: 1, Action: "k8s_revert", Status: "pending", Params: params}}
	b, _ := json.Marshal(fx.detail(t).Remediations[0].Params)
	if strings.Contains(string(b), "hunter") || !strings.Contains(string(b), `"value":"a:1"`) || !strings.Contains(string(b), "(hidden)") {
		t.Errorf("%s", b)
	}
	if params["applyExpect"].(map[string]any)["fields"].([]any)[0].(map[string]any)["value"] != "hunter2" {
		t.Error("the stored map was changed")
	}
}

func TestParamsOfLeavesAnExpectWithoutFieldsAlone(t *testing.T) {
	got := paramsOf(map[string]any{"applyExpect": map[string]any{"note": "x"}})
	if e := got["applyExpect"].(map[string]any); len(e) != 1 || e["note"] != "x" {
		t.Errorf("%v", got)
	}
}
