package postmortem

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

func newDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestNilPoolStoreIsInert(t *testing.T) {
	s := NewStore(nil)
	ctx := context.Background()
	if _, err := s.Store(ctx, 1, "U1", "md", "b"); err == nil {
		t.Error("a nil pool cannot store")
	}
	if d, err := s.Latest(ctx, 1); d != nil || err != nil {
		t.Error("latest on a nil pool is nothing")
	}
	if s.Exists(ctx, 1) {
		t.Error("exists on a nil pool is false")
	}
	if f, err := s.Facts(ctx, 1); f != nil || err != nil {
		t.Error("facts on a nil pool is nothing")
	}
}

func TestStoreKeepsEveryDraftAndLatestIsTheNewest(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	exec(t, pool, `INSERT INTO incidents (id, alertname, rca) VALUES (7, 'A', 'r')`)
	s := NewStore(pool)
	if s.Exists(ctx, 7) {
		t.Fatal("no draft yet")
	}
	id1, err := s.Store(ctx, 7, "U1", "first\x00 draft", "glm")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s.Store(ctx, 7, "", "second", "light route")
	if err != nil || id2 <= id1 {
		t.Fatalf("ids %d %d err %v", id1, id2, err)
	}
	d, err := s.Latest(ctx, 7)
	if err != nil || d == nil || d.ID != id2 || d.Markdown != "second" || d.RequestedBy != nil || *d.Backend != "light route" {
		t.Fatalf("latest = %+v err %v", d, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM postmortems WHERE incident_id = 7 AND markdown LIKE 'first draft'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("a NUL is cleaned, never fails the insert: n=%d err=%v", n, err)
	}
	if !s.Exists(ctx, 7) {
		t.Fatal("exists")
	}
	if d, _ := s.Latest(ctx, 8); d != nil {
		t.Fatal("another incident has no draft")
	}
}

func TestFactsGathersEverySourceAndNamesTheOnesItCouldNotRead(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	exec(t, pool, `INSERT INTO incidents (id, alertname, namespace, severity, assessed_severity, alert_started_at, created_at, resolved_at, resolved_by, root_cause, rca, thread_ts, changes)
	  VALUES (7, 'HighLatency', 'sample-apps', 'high', 'high', '2026-10-14T10:00:00Z', '2026-10-14T10:00:05Z', '2026-10-14T10:20:00Z', 'alertmanager', 'rc', 'the rca', '100.1',
	  '{"namespace":"sample-apps","window":{"from":"a","to":"b"},"changes":[{"at":"2026-10-14T09:50:00.000Z","source":"cluster","kind":"spec-change","workload":"Deployment/x","revision":"5"}],"commits":[],"unread":[],"subjects":["x"]}')`)
	exec(t, pool, `INSERT INTO incidents (id, alertname, rca, subjects, created_at, parent_id) VALUES (8, 'Child', 'merged', '["x","y"]', '2026-10-14T10:06:00Z', 7)`)
	exec(t, pool, `INSERT INTO remediations (id, incident_id, action, params, status, approved_by, created_at, executed_at, result)
	  VALUES (1, 7, 'rollback', '{"summary":"revert x"}', 'succeeded', 'U1', '2026-10-14T10:05:00Z', '2026-10-14T10:08:00Z', 'ok'), (2, 7, 'restart', '{}', 'proposed', NULL, '2026-10-14T10:09:00Z', NULL, NULL)`)
	exec(t, pool, `INSERT INTO remediation_checks (remediation_id, incident_id, channel, thread_ts, target, due_at, verdict) VALUES (1, 7, 'C', '100.1', '{}', now(), 'recovered')`)
	exec(t, pool, `INSERT INTO incident_feedback (incident_id, slack_user, confirmed_root_cause, outcome, created_at) VALUES (7, 'U1', 'bad value', 'resolved', '2026-10-14T10:30:00Z')`)
	exec(t, pool, `INSERT INTO agent_events (thread_ts, seq, kind, payload, created_at) VALUES
	  ('100.1', 0, 'start', '{"run":"r1","phase":"investigate"}', '2026-10-14T10:01:00Z'),
	  ('100.1', 1, 'end', '{"run":"r1"}', '2026-10-14T10:04:00Z'),
	  ('100.1', 2, 'start', '{"run":"r2","phase":"investigate"}', '2026-10-14T11:00:00Z'),
	  ('100.1/sub-1', 0, 'start', '{"run":"r3","phase":"investigate"}', '2026-10-14T10:02:00Z')`)

	f, err := NewStore(pool).Facts(ctx, 7)
	if err != nil || f == nil {
		t.Fatalf("facts: %v %v", f, err)
	}
	if f.Incident.Alertname != "HighLatency" || *f.Incident.Namespace != "sample-apps" || f.Incident.AlertStartedAt != "2026-10-14T10:00:00.000Z" || f.Incident.ResolvedBy != "alertmanager" {
		t.Errorf("incident = %+v", f.Incident)
	}
	if f.Changes == nil || f.Changes.Changes[0].Workload != "Deployment/x" {
		t.Errorf("changes = %+v", f.Changes)
	}
	if len(f.Remediations) != 2 || f.Remediations[0].Summary != "revert x" || *f.Remediations[0].Verdict != "recovered" || f.Remediations[1].Summary != "(remediation)" || f.Remediations[1].Verdict != nil {
		t.Errorf("remediations = %+v", f.Remediations)
	}
	if len(f.Related) != 1 || f.Related[0].ID != 8 || strings.Join(f.Related[0].Subjects, ",") != "x,y" {
		t.Errorf("related = %+v", f.Related)
	}
	if len(f.Confirmed) != 1 || *f.Confirmed[0].RootCause != "bad value" {
		t.Errorf("confirmed = %+v", f.Confirmed)
	}
	if f.Investigation == nil || f.Investigation.StartedAt != "2026-10-14T10:01:00.000Z" || f.Investigation.EndedAt != "2026-10-14T10:04:00.000Z" {
		t.Errorf("the FIRST run on the incident's own thread, matched by run id: %+v", f.Investigation)
	}
	if len(f.Unavailable) != 0 {
		t.Errorf("unavailable = %v", f.Unavailable)
	}
}

func TestFactsOfAnIncidentWithoutAThreadOrASourceTable(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	exec(t, pool, `INSERT INTO incidents (id, alertname, rca) VALUES (9, 'A', 'r')`)
	f, err := NewStore(pool).Facts(ctx, 9)
	if err != nil || f == nil || f.Investigation != nil || f.Changes != nil || len(f.Unavailable) != 0 {
		t.Fatalf("no thread is an absence, not a failure: %+v %v", f, err)
	}
	if f, err := NewStore(pool).Facts(ctx, 404); f != nil || err != nil {
		t.Fatal("an unknown incident has no facts")
	}
	exec(t, pool, `DROP TABLE incident_feedback`)
	exec(t, pool, `DROP TABLE remediation_checks`)
	exec(t, pool, `DROP TABLE remediations`)
	f, err = NewStore(pool).Facts(ctx, 9)
	if err != nil || f == nil || strings.Join(f.Unavailable, "|") != "remediations|confirmed feedback" {
		t.Fatalf("an unreadable source is named, the rest still comes back: %+v %v", f, err)
	}
}
