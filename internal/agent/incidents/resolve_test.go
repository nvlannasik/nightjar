package incidents

import (
	"context"
	"testing"
	"time"
)

func TestMarkResolvedFlipsNewestUnresolved(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	ctx := context.Background()
	ins := `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts, root_cause, assessed_severity, created_at)
		VALUES ('X',$1,'rca',$2,$3,$4,$5, now() - $6::int * interval '1 hour') RETURNING id`
	seed(t, pool, ins, "ns", "C", "old.1", "old cause", nil, 5)
	newest := seed(t, pool, ins, "ns", "C123", "1720.99", "pool leak", "critical", 1)
	seed(t, pool, ins, "other", "C", "o.1", "x", nil, 0) // another namespace: untouched
	got, err := s.MarkResolved(ctx, nil, map[string]string{"alertname": "X", "namespace": "ns"})
	if err != nil {
		t.Fatal(err)
	}
	want := ResolvedThread{ID: newest, Channel: "C123", ThreadTs: "1720.99", AssessedSeverity: "critical", HasRootCause: true}
	if got == nil || *got != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
	var by string
	var cleared any
	if err := pool.QueryRow(ctx, `SELECT resolved_by, cleared_seen_at FROM incidents WHERE id=$1`, newest).Scan(&by, &cleared); err != nil || by != "alertmanager" || cleared != nil {
		t.Fatal(by, cleared, err)
	}
	// the next one takes the older row; then nothing is left in that namespace
	if g, _ := s.MarkResolved(ctx, nil, map[string]string{"alertname": "X", "namespace": "ns"}); g == nil || g.ThreadTs != "old.1" {
		t.Fatalf("%+v", g)
	}
	if g, err := s.MarkResolved(ctx, nil, map[string]string{"alertname": "X", "namespace": "ns"}); g != nil || err != nil {
		t.Fatalf("%+v %v", g, err)
	}
	// no namespace label matches only a NULL namespace (IS NOT DISTINCT FROM), never "other"
	if g, _ := s.MarkResolved(ctx, nil, map[string]string{"alertname": "X"}); g != nil {
		t.Fatalf("%+v", g)
	}
	if g, err := s.MarkResolved(ctx, nil, map[string]string{"namespace": "ns"}); g != nil || err != nil {
		t.Fatal(g, err)
	}
}

// TestMarkResolvedClaimsOnce: a second resolve of the same group (another pod, a retried webhook)
// that is already past its subselect when the first commits must get nothing, so exactly one pod
// posts the checkmark. Deterministic: a transaction holds the row's lock, the resolve is started
// and polled until Postgres reports it waiting on that lock, then the transaction commits. The
// resolve's subselect read the row as open (the transaction is uncommitted), so only the outer
// `resolved_at IS NULL` stops it from claiming a row that is now closed.
func TestMarkResolvedClaimsOnce(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	ctx := context.Background()
	id := seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts) VALUES ('X','ns','rca','C','1.1') RETURNING id`)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // already committed on the happy path
	if _, err := tx.Exec(ctx, `UPDATE incidents SET resolved_at = now(), resolved_by = 'first' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	type result struct {
		got *ResolvedThread
		err error
	}
	done := make(chan result, 1)
	go func() {
		g, err := s.MarkResolved(ctx, nil, map[string]string{"alertname": "X", "namespace": "ns"})
		done <- result{g, err}
	}()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case r := <-done:
			t.Fatalf("MarkResolved returned without waiting on the lock: %+v %v", r.got, r.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("MarkResolved never waited on the row lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.got != nil {
		t.Fatalf("the loser got the row: %+v %v", r.got, r.err)
	}
	var by string
	if err := pool.QueryRow(ctx, `SELECT resolved_by FROM incidents WHERE id=$1`, id).Scan(&by); err != nil || by != "first" {
		t.Fatalf("resolved_by = %q %v", by, err)
	}
}

func TestMarkResolvedScopedToCluster(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts, cluster) VALUES ('X','ns','rca','C','stg.1','stg') RETURNING id`)
	seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts) VALUES ('X','ns','rca','C','dev.1') RETURNING id`)
	lab := map[string]string{"alertname": "X", "namespace": "ns"}
	g, err := s.MarkResolved(context.Background(), &Scope{sp("stg"), sp("dev")}, lab)
	if err != nil || g == nil || g.ThreadTs != "stg.1" {
		t.Fatalf("%+v %v", g, err)
	}
	// a raw scope with no cluster at all matches neither row (a NULL cluster reads as dev, not as none).
	// ResolveIncident never builds one in strict mode: an unlabelled alert resolves against the local cluster.
	if g, _ := s.MarkResolved(context.Background(), &Scope{nil, sp("dev")}, lab); g != nil {
		t.Fatalf("%+v", g)
	}
	if g, _ := s.MarkResolved(context.Background(), &Scope{sp("dev"), sp("dev")}, lab); g == nil || g.ThreadTs != "dev.1" {
		t.Fatalf("%+v", g)
	}
}

func TestGroupLookups(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	ctx := context.Background()
	grp := `{"alertname":"FluxControllerDown","pod":"p","node":"worker1"}`
	ins := `INSERT INTO incidents (alertname, rca, channel, thread_ts, group_labels, created_at, resolved_at, parent_id)
		VALUES ('FluxControllerDown',$1,'C',$2,$3::jsonb, now() - $4::int * interval '1 hour', CASE WHEN $5::int IS NULL THEN NULL ELSE now() - $5::int * interval '1 minute' END, NULL) RETURNING id`
	// jsonb equality ignores key order; a different node never matches
	openID := seed(t, pool, ins, "rca", "open.1", `{"node":"worker1","pod":"p","alertname":"FluxControllerDown"}`, 2, nil)
	seed(t, pool, ins, "rca", "othernode.1", `{"alertname":"FluxControllerDown","pod":"p","node":"worker2"}`, 1, nil)
	seed(t, pool, ins, "Merged into #1", "child.1", grp, 0, nil)
	seed(t, pool, ins, "rca", "stale.1", grp, 100, nil) // open past the 72 h cap
	labels := map[string]string{"alertname": "FluxControllerDown", "pod": "p", "node": "worker1"}

	got, err := s.OpenForGroup(ctx, labels, DefaultOpenForGroupHours)
	if err != nil || got == nil || got.ID != openID || got.ThreadTs != "open.1" || got.Channel != "C" || got.At.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	if g, _ := s.OpenForGroup(ctx, map[string]string{"alertname": "Nope"}, 72); g != nil {
		t.Fatal(g)
	}
	// a flap: resolved within the window
	if g, _ := s.RecentlyResolved(ctx, labels, 10); g != nil {
		t.Fatalf("nothing is resolved yet: %+v", g)
	}
	if _, err := pool.Exec(ctx, `UPDATE incidents SET resolved_at = now() - interval '4 minutes' WHERE id = $1`, openID); err != nil {
		t.Fatal(err)
	}
	g, err := s.RecentlyResolved(ctx, labels, 10)
	if err != nil || g == nil || g.ID != openID || g.ThreadTs != "open.1" {
		t.Fatalf("%+v %v", g, err)
	}
	if g, _ := s.RecentlyResolved(ctx, labels, 3); g != nil {
		t.Fatalf("outside the window: %+v", g)
	}
	if g, _ := s.OpenForGroup(ctx, labels, 72); g != nil {
		t.Fatalf("resolved is not open: %+v", g)
	}
}

func TestOpenRelatableAndWithLabels(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	ctx := context.Background()
	ins := `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts, group_labels, subjects, created_at, alert_started_at)
		VALUES ($1,'ns','rca','C',$2,'{"a":"b"}'::jsonb,$3::jsonb, now() - $4::int * interval '1 minute', $5) RETURNING id`
	started := ts(t, "2026-11-02T10:00:00Z")
	a := seed(t, pool, ins, "A", "a.1", `["svc/a"]`, 5, started)
	seed(t, pool, ins, "B", "b.1", nil, 10, nil)
	seed(t, pool, ins, "Old", "old.1", nil, 90, nil)
	pool.Exec(ctx, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts, created_at) VALUES ('Child','ns','Merged into #1','C','c.1', now())`)
	rows, err := s.OpenRelatable(ctx, "ns", 30, nil)
	if err != nil || len(rows) != 2 || rows[0].ID != a || rows[0].ThreadTs != "a.1" || rows[0].Subjects[0] != "svc/a" ||
		rows[0].StartedAt != started.UnixMilli() || rows[0].Resolved || rows[1].Alertname != "B" || len(rows[1].Subjects) != 0 {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows[1].StartedAt == started.UnixMilli() || rows[1].StartedAt == 0 {
		t.Fatalf("B falls back to created_at: %d", rows[1].StartedAt)
	}
	lab, err := s.OpenWithLabels(ctx, 30, nil)
	if err != nil || len(lab) != 2 || lab[0].Alertname != "A" || lab[0].GroupLabels["a"] != "b" || lab[0].Channel != "C" {
		t.Fatalf("%+v %v", lab, err)
	}
}

func TestResolveIncidentScope(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	ctx := context.Background()
	seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts, cluster) VALUES ('X','ns','rca','C','stg.1','stg') RETURNING id`)
	seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts) VALUES ('X','ns','rca','C','dev.1') RETURNING id`)
	lab := func(extra ...string) map[string]string {
		m := map[string]string{"alertname": "X", "namespace": "ns"}
		if len(extra) > 0 {
			m["cluster"] = extra[0]
		}
		return m
	}
	// an unlabelled resolve closes the NULL-cluster row, the local one (TS wiring: {cluster:"dev", local:"dev"})
	if g, err := s.ResolveIncident(ctx, lab()); err != nil || g == nil || g.ThreadTs != "dev.1" {
		t.Fatalf("unlabelled: %+v %v", g, err)
	}
	// so does a label the registry does not know
	seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts) VALUES ('X','ns','rca','C','dev.2') RETURNING id`)
	if g, _ := s.ResolveIncident(ctx, lab("nope")); g == nil || g.ThreadTs != "dev.2" {
		t.Fatalf("unknown label: %+v", g)
	}
	// a stg alert closes only stg's row
	if g, _ := s.ResolveIncident(ctx, lab("stg")); g == nil || g.ThreadTs != "stg.1" {
		t.Fatalf("stg: %+v", g)
	}
	if g, _ := s.ResolveIncident(ctx, lab("stg")); g != nil {
		t.Fatalf("nothing left: %+v", g)
	}
	// single-cluster mode: no predicate at all
	seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts, cluster) VALUES ('X','ns','rca','C','any.1','whatever') RETURNING id`)
	if g, _ := New(pool, cluster0).ResolveIncident(ctx, lab()); g == nil || g.ThreadTs != "any.1" {
		t.Fatalf("single-cluster: %+v", g)
	}
}
