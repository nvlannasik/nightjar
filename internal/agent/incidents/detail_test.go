package incidents

import (
	"context"
	"testing"
	"time"
)

func TestDetailNulls(t *testing.T) {
	pool := newDB(t)
	id := seed(t, pool, `INSERT INTO incidents (alertname, rca) VALUES ('Bare', '') RETURNING id`)
	d, err := New(pool, multi).Detail(context.Background(), id)
	if err != nil || d == nil {
		t.Fatal(d, err)
	}
	if d.Namespace != nil || d.Severity != nil || d.RootCause != nil || d.Confidence != nil || d.Channel != nil ||
		d.ThreadTs != nil || d.ParentID != nil || d.ResolvedAt != nil || d.Changes != nil || d.RCA != "" {
		t.Errorf("nulls: %+v", d)
	}
	if d.Cluster == nil || *d.Cluster != "dev" {
		t.Errorf("a NULL cluster reads as the local one: %v", d.Cluster)
	}
	if d2, err := New(pool, multi).Detail(context.Background(), id+1); d2 != nil || err != nil {
		t.Errorf("missing: %v %v", d2, err)
	}
}

func TestDetailFull(t *testing.T) {
	pool := newDB(t)
	parent := seed(t, pool, `INSERT INTO incidents (alertname, rca) VALUES ('P', 'r') RETURNING id`)
	id := seed(t, pool, `INSERT INTO incidents (alertname, namespace, severity, confidence, root_cause, rca, channel, thread_ts, changes, parent_id, cluster)
		VALUES ('A', 'ns', 'high', 'High', 'rc', 'the rca', 'C1', '17.1', '{"changes":[]}', $1, 'stg') RETURNING id`, parent)
	d, err := New(pool, multi).Detail(context.Background(), id)
	if err != nil || d == nil {
		t.Fatal(d, err)
	}
	if *d.Confidence != "High" || *d.Channel != "C1" || *d.ThreadTs != "17.1" || *d.ParentID != parent || *d.Cluster != "stg" ||
		d.RCA != "the rca" || string(d.Changes) != `{"changes": []}` {
		t.Errorf("%+v changes=%s", d, d.Changes)
	}
}

func TestChildrenAndFeedback(t *testing.T) {
	pool := newDB(t)
	p := seed(t, pool, `INSERT INTO incidents (alertname, rca) VALUES ('P', 'r') RETURNING id`)
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	seed(t, pool, `INSERT INTO incidents (alertname, rca, parent_id, subjects, created_at) VALUES ('late', '', $1, '["a","b"]', $2) RETURNING id`, p, t0.Add(time.Hour))
	seed(t, pool, `INSERT INTO incidents (alertname, rca, parent_id, created_at) VALUES ('early', '', $1, $2) RETURNING id`, p, t0)
	s := New(pool, multi)
	kids, err := s.Children(context.Background(), p)
	if err != nil || len(kids) != 2 || kids[0].Alertname != "early" || kids[1].Alertname != "late" {
		t.Fatal(kids, err)
	}
	if kids[0].Subjects == nil || len(kids[0].Subjects) != 0 || len(kids[1].Subjects) != 2 {
		t.Errorf("subjects: %v %v", kids[0].Subjects, kids[1].Subjects)
	}
	seed(t, pool, `INSERT INTO incident_feedback (incident_id, slack_user, outcome) VALUES ($1, 'U1', 'resolved') RETURNING id`, p)
	fb, err := s.FeedbackOf(context.Background(), p)
	if err != nil || len(fb) != 1 || *fb[0].SlackUser != "U1" || fb[0].ConfirmedRootCause != nil || *fb[0].Outcome != "resolved" {
		t.Fatal(fb, err)
	}
}

// fired_at is alert_started_at, nil when it was not recorded; the list, the detail and the children all carry it.
func TestFiredAt(t *testing.T) {
	pool := newDB(t)
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	p := seed(t, pool, `INSERT INTO incidents (alertname, rca, alert_started_at) VALUES ('P', 'r', $1) RETURNING id`, start)
	seed(t, pool, `INSERT INTO incidents (alertname, rca, parent_id, alert_started_at) VALUES ('K', '', $1, $2) RETURNING id`, p, start.Add(time.Minute))
	bare := seed(t, pool, `INSERT INTO incidents (alertname, rca) VALUES ('B', 'r') RETURNING id`)
	s := New(pool, multi)
	d, err := s.Detail(context.Background(), p)
	if err != nil || d.AlertStartedAt == nil || !d.AlertStartedAt.Equal(start) {
		t.Fatalf("detail: %+v %v", d, err)
	}
	if b, _ := s.Detail(context.Background(), bare); b.AlertStartedAt != nil {
		t.Errorf("unrecorded: %v", b.AlertStartedAt)
	}
	kids, err := s.Children(context.Background(), p)
	if err != nil || len(kids) != 1 || kids[0].AlertStartedAt == nil || !kids[0].AlertStartedAt.Equal(start.Add(time.Minute)) {
		t.Errorf("children: %+v %v", kids, err)
	}
	pg, err := s.List(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, r := range pg.Rows {
		if r.ID == p && r.AlertStartedAt != nil && r.AlertStartedAt.Equal(start) {
			got++
		}
		if r.ID == bare && r.AlertStartedAt != nil {
			t.Errorf("list unrecorded: %v", r.AlertStartedAt)
		}
	}
	if got != 1 {
		t.Errorf("list rows: %+v", pg.Rows)
	}
}
