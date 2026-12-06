package gitops

import (
	"strings"
	"testing"
)

const validDry = `{"requestId":"req-1","op":"dry_run","helmRelease":{"name":"ingress","namespace":"nginx-ingress"},"action":"set_image","changes":[{"field":"image","from":"a:1","to":"a:2"}]}`

func TestParseAcceptsAWellFormedRequest(t *testing.T) {
	r, id, err := ParseRequest(validDry)
	if err != nil || id != "req-1" || r.Op != "dry_run" || r.Action != "set_image" {
		t.Fatalf("got %+v %q %v", r, id, err)
	}
}

func TestParseRejectsPoison(t *testing.T) {
	with := func(old, repl string) string { return strings.Replace(validDry, old, repl, 1) }
	for name, body := range map[string]string{
		"not json":          "not json",
		"not an object":     "[1]",
		"empty requestId":   with(`"req-1"`, `""`),
		"unknown op":        with("dry_run", "delete_repo"),
		"unknown action":    with("set_image", "rm_rf"),
		"no namespace":      with(`,"namespace":"nginx-ingress"`, ""),
		"changes not array": with(`[{"field":"image","from":"a:1","to":"a:2"}]`, `"nope"`),
		"pathPrefix number": with(`"op"`, `"pathPrefix":5,"op"`),
		"pathPrefix null":   with(`"op"`, `"pathPrefix":null,"op"`),
	} {
		if _, _, err := ParseRequest(body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseHistoryNeedsParseableSince(t *testing.T) {
	h := func(extra string) string {
		return `{"requestId":"r","op":"history","helmRelease":{"name":"a","namespace":"b"}` + extra + `}`
	}
	r, _, err := ParseRequest(h(`,"since":"2026-10-08T00:00:00Z"`))
	if err != nil || r.Since != "2026-10-08T00:00:00Z" {
		t.Fatalf("got %+v %v", r, err)
	}
	for _, extra := range []string{`,"since":"yesterday"`, ``} {
		if _, _, err := ParseRequest(h(extra)); err == nil {
			t.Errorf("accepted %q", extra)
		}
	}
	// the change ops stay strict: a since does not make a dry_run
	if _, _, err := ParseRequest(`{"requestId":"r","op":"dry_run","helmRelease":{"name":"a","namespace":"b"},"since":"2026-10-08T00:00:00Z"}`); err == nil {
		t.Error("dry_run without action/changes accepted")
	}
}

func TestParseRevertNeedsHexShaAndBoolDryRun(t *testing.T) {
	base := func(extra string) string {
		return `{"requestId":"r","op":"revert_pr","helmRelease":{"name":"a","namespace":"b"}` + extra + `}`
	}
	r, _, err := ParseRequest(base(`,"sha":"abc1234","dryRun":true`))
	if err != nil || r.SHA != "abc1234" || r.DryRun == nil || !*r.DryRun {
		t.Fatalf("got %+v %v", r, err)
	}
	for _, extra := range []string{`,"sha":"HEAD~1"`, ``, `,"sha":"abc1234","dryRun":"yes"`, `,"sha":"ABC1234"`, `,"sha":"abc123"`} {
		if _, _, err := ParseRequest(base(extra)); err == nil {
			t.Errorf("accepted %q", extra)
		}
	}
}

func TestParseLocateTargets(t *testing.T) {
	loc := func(targets string) string {
		return `{"requestId":"r1","op":"locate","pathPrefix":"apps/dev/applications","targets":` + targets + `}`
	}
	r, _, err := ParseRequest(loc(`[{"name":"orders-api","namespace":"flux-app","current":{"image":"x:1","replicas":2}}]`))
	if err != nil || r.Op != "locate" || *r.Targets[0].Current.Replicas != 2 {
		t.Fatalf("got %+v %v", r, err)
	}
	many := func(n int) string {
		return "[" + strings.TrimSuffix(strings.Repeat(`{"name":"a","namespace":"b","current":{"replicas":1}},`, n), ",") + "]"
	}
	if _, _, err := ParseRequest(loc(many(50))); err != nil {
		t.Errorf("50 targets: %v", err)
	}
	for name, targets := range map[string]string{
		"empty":           `[]`,
		"51":              many(51),
		"no namespace":    `[{"name":"a"}]`,
		"no current":      `[{"name":"a","namespace":"b"}]`,
		"replicas string": `[{"name":"a","namespace":"b","current":{"replicas":"2"}}]`,
		"image number":    `[{"name":"a","namespace":"b","current":{"image":3}}]`,
		"component num":   `[{"name":"a","namespace":"b","current":{},"component":1}]`,
		"not an array":    `"x"`,
	} {
		if _, _, err := ParseRequest(loc(targets)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := ParseRequest(`{"requestId":"r1","op":"locate","pathPrefix":4,"targets":` + many(1) + `}`); err == nil {
		t.Error("locate with a numeric pathPrefix accepted")
	}
}

// A malformed incident part decorates nothing but must not stop the PR (checksSection drops it too).
func TestParseDropsMalformedIncidentParts(t *testing.T) {
	body := strings.Replace(validDry, `"changes"`, `"incident":{"summary":5,"threadUrl":"https://t","checks":[{"name":5,"status":"ok","detail":"x"},{"name":"n","status":"ok","detail":"d"},7]},"changes"`, 1)
	r, _, err := ParseRequest(body)
	if err != nil || r.Incident == nil || r.Incident.Summary != "" || r.Incident.ThreadURL != "https://t" || len(r.Incident.Checks) != 1 {
		t.Fatalf("got %+v %v", r.Incident, err)
	}
	if r, _, err := ParseRequest(strings.Replace(validDry, `"changes"`, `"incident":"x","changes"`, 1)); err != nil || r.Incident != nil {
		t.Fatalf("a non-object incident: %+v %v", r.Incident, err)
	}
}

func TestParseReturnsTheRequestIDOfAPoisonBody(t *testing.T) {
	_, id, err := ParseRequest(strings.Replace(validDry, "dry_run", "nope", 1))
	if err == nil || id != "req-1" {
		t.Fatalf("id %q err %v", id, err)
	}
}
