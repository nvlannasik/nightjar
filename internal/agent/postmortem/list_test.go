package postmortem

import (
	"context"
	"testing"
	"time"
)

func TestListIsTheNewestDraftPerIncident(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	exec(t, pool, `INSERT INTO incidents (id, alertname, namespace, severity, rca) VALUES (1,'A','n','critical','r'),(2,'B',NULL,NULL,'r'),(3,'C',NULL,NULL,'r')`)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, d := range []struct {
		inc  int
		by   *string
		age  time.Duration
		bknd string
	}{{1, nil, 0, "old"}, {1, nil, time.Hour, "mid"}, {1, ptr("U1"), 2 * time.Hour, "new"}, {2, nil, 90 * time.Minute, "b"}} {
		exec(t, pool, `INSERT INTO postmortems (incident_id, requested_by, backend, markdown, created_at) VALUES ($1,$2,$3,$4,$5)`,
			d.inc, d.by, d.bknd, "md", base.Add(d.age))
	}
	got, err := NewStore(pool).List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	a, b := got[0], got[1]
	if a.IncidentID != 1 || a.Revisions != 3 || *a.Backend != "new" || *a.RequestedBy != "U1" || *a.Namespace != "n" || *a.Severity != "critical" || !a.CreatedAt.Equal(base.Add(2*time.Hour)) {
		t.Errorf("newest first: %+v", a)
	}
	if b.IncidentID != 2 || b.Revisions != 1 || b.Namespace != nil || b.Severity != nil || b.RequestedBy != nil {
		t.Errorf("%+v", b)
	}
}

func TestListIsBoundedAndNeverNil(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	if got, err := s.List(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := NewStore(nil).List(ctx); err != nil || got == nil {
		t.Fatalf("nil pool: %v %v", got, err)
	}
	exec(t, pool, `INSERT INTO incidents (id, alertname, rca) SELECT g, 'A', 'r' FROM generate_series(1,105) g`)
	exec(t, pool, `INSERT INTO postmortems (incident_id, markdown) SELECT g, 'm' FROM generate_series(1,105) g`)
	if got, err := s.List(ctx); err != nil || len(got) != 100 {
		t.Fatalf("%d %v", len(got), err)
	}
}

func ptr(s string) *string { return &s }
