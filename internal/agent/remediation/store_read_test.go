package remediation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestForIncident(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	var inc int64
	if err := pool.QueryRow(ctx, `INSERT INTO incidents (alertname, rca) VALUES ('A', '') RETURNING id`).Scan(&inc); err != nil {
		t.Fatal(err)
	}
	var proposed, approved int64
	if err := pool.QueryRow(ctx, `INSERT INTO remediations (incident_id, action, params, status, created_at)
		VALUES ($1, 'k8s_scale', '{"replicas": 3, "nested": {"a": [1]}}', 'rejected', now() - interval '1 hour') RETURNING id`, inc).Scan(&proposed); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO remediations (incident_id, action, params, status, approved_by, result, executed_at)
		VALUES ($1, 'k8s_delete', '{"target": "x", "backupManifest": "SECRET-DATA"}', 'succeeded', 'U9', 'done', now()) RETURNING id`, inc).Scan(&approved); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO remediation_checks (remediation_id, incident_id, channel, thread_ts, target, due_at, status, verdict, detail)
		VALUES ($1, $2, 'c', 't', '{}', now(), 'done', 'recovered', 'pods ready')`, approved, inc); err != nil {
		t.Fatal(err)
	}
	got, err := NewStore(pool).ForIncident(ctx, inc)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	p, a := got[0], got[1]
	if p.ID != proposed || p.Check != nil || p.HasBackup || p.Params["replicas"] != float64(3) || p.ApprovedBy != nil {
		t.Errorf("proposed: %+v", p)
	}
	if _, ok := p.Params["nested"].(map[string]any); !ok {
		t.Errorf("nested params: %#v", p.Params)
	}
	if a.ID != approved || !a.HasBackup || *a.ApprovedBy != "U9" || a.Check == nil || a.Check.Status != "done" ||
		*a.Check.Verdict != "recovered" || *a.Check.Detail != "pods ready" || a.Check.CheckedAt != nil || a.Check.DueAt == nil {
		t.Errorf("approved: %+v check=%+v", a, a.Check)
	}
	if _, ok := a.Params["backupManifest"]; ok || a.Params["target"] != "x" {
		t.Errorf("the manifest must stay in the database: %v", a.Params)
	}
	if none, err := NewStore(pool).ForIncident(ctx, inc+1); err != nil || none == nil || len(none) != 0 {
		t.Errorf("no rows is an empty list: %v %v", none, err)
	}
}

const secretData = "hunter2-invented-config-value"

// orphanResultJSON is k8s_delete_orphan's reply in its field order, cut at 2000 characters as Finish does.
func orphanResultJSON(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(struct {
		Action         string         `json:"action"`
		Target         string         `json:"target"`
		ManagedBy      string         `json:"managedBy"`
		CreatedAt      string         `json:"createdAt"`
		AgeDays        int            `json:"ageDays"`
		DryRun         bool           `json:"dryRun"`
		BackupManifest map[string]any `json:"backupManifest"`
		RestoreWith    string         `json:"restoreWith"`
		Result         string         `json:"result"`
	}{"delete_orphan", "ConfigMap/ns/old", "none", "2026-01-01T00:00:00Z", 30, false,
		map[string]any{"kind": "ConfigMap", "data": map[string]any{"password": secretData}},
		"kubectl apply -f - <<'EOF'\n<the manifest above, as YAML>\nEOF", "deleted; restore by re-applying backupManifest"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b[:min(len(b), 2000)])
}

func TestForIncidentWithholdsBackupInResult(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	var inc int64
	if err := pool.QueryRow(ctx, `INSERT INTO incidents (alertname, rca) VALUES ('A', '') RETURNING id`).Scan(&inc); err != nil {
		t.Fatal(err)
	}
	res := orphanResultJSON(t)
	params := `{"target": "x", "backupManifest": {"data": {"password": "` + secretData + `"}}}`
	// one row per case, the unique index allows one ACTIVE row only, so every row is finished
	for i, c := range []struct{ params, result string }{
		{params, res},                         // both columns
		{`{"target": "x"}`, res},              // a failed SaveBackup: only in result
		{params, "deleted"},                   // only in params
		{`{"target": "x"}`, "scaled to 2 ok"}, // an ordinary result
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO remediations (incident_id, action, params, status, result, created_at)
			VALUES ($1, 'a', $2::jsonb, 'succeeded', $3, now() + $4 * interval '1 second')`, inc, c.params, c.result, i); err != nil {
			t.Fatal(err)
		}
	}
	got, err := NewStore(pool).ForIncident(ctx, inc)
	if err != nil || len(got) != 4 {
		t.Fatal(got, err)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), secretData) {
		t.Fatalf("the manifest's data leaked: %s", b)
	}
	for i, want := range []struct {
		backup, resultKept bool
	}{{true, false}, {true, false}, {true, true}, {false, true}} {
		if got[i].HasBackup != want.backup || (got[i].Result != nil) != want.resultKept {
			t.Errorf("case %d: has_backup=%v result=%v", i, got[i].HasBackup, got[i].Result)
		}
	}
	if *got[3].Result != "scaled to 2 ok" || *got[2].Result != "deleted" {
		t.Error("an ordinary result is returned unchanged")
	}
}

func TestDecisionsByUserCountsTheLast30DaysPerDecider(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	var inc int64
	if err := pool.QueryRow(ctx, `INSERT INTO incidents (alertname, rca) VALUES ('A', '') RETURNING id`).Scan(&inc); err != nil {
		t.Fatal(err)
	}
	add := func(status, by, age string, executed bool) {
		t.Helper()
		var by2 *string
		if by != "" {
			by2 = &by
		}
		at := "NULL"
		if executed {
			at = "now() - interval '1 hour'"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO remediations (incident_id, action, params, status, approved_by, created_at, executed_at)
			VALUES ($1, 'k8s_scale', '{}', $2, $3, now() - $4::interval, `+at+`)`, inc, status, by2, age); err != nil {
			t.Fatal(err)
		}
	}
	add("succeeded", "UAAA1", "1 day", true)
	add("failed", "UAAA1", "2 days", true)
	add("rejected", "UAAA1", "3 days", false)
	add("rejected", "UBBB2", "1 day", false)
	add("succeeded", "UAAA1", "31 days", true) // too old
	add("expired", "", "1 day", false)         // nobody decided
	add("succeeded", "old-row: not a slack id", "1 day", true)
	got, err := NewStore(pool).DecisionsByUser(ctx)
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	a := got[0]
	if a.User != "UAAA1" || a.Approved != 2 || a.Rejected != 1 || a.LastApproval == nil {
		t.Errorf("%+v", a)
	}
	var b Decisions
	for _, d := range got {
		if d.User == "UBBB2" {
			b = d
		}
	}
	if b.Approved != 0 || b.Rejected != 1 || b.LastApproval != nil {
		t.Errorf("a rejection has no decision time: %+v", b)
	}
	foundOdd := false
	for _, d := range got {
		foundOdd = foundOdd || d.User == "old-row: not a slack id"
	}
	if !foundOdd {
		t.Errorf("an old row's decider is kept as it is: %+v", got)
	}
}
