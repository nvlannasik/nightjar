package remediation

import (
	"context"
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
