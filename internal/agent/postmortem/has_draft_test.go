package postmortem

import (
	"context"
	"testing"
)

func TestHasDraft(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO incidents (alertname, rca) VALUES ('A', '') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	s := NewStore(pool)
	if has, err := s.HasDraft(ctx, id); has || err != nil {
		t.Fatal(has, err)
	}
	exec(t, pool, `INSERT INTO postmortems (incident_id, markdown) VALUES ($1, 'm')`, id)
	if has, err := s.HasDraft(ctx, id); !has || err != nil {
		t.Fatal(has, err)
	}
	if has, err := NewStore(nil).HasDraft(ctx, id); has || err != nil {
		t.Fatal("a nil pool has none", has, err)
	}
}
