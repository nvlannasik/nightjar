package incidents

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nvlannasik/nightjar/internal/agent/trace"
)

func seedRun(t *testing.T, pool *pgxpool.Pool, thread string, gates ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO agent_events (thread_ts, seq, kind, payload) VALUES ($1, 0, 'start', '{}')`, thread); err != nil {
		t.Fatal(err)
	}
	for _, g := range gates {
		if _, err := pool.Exec(ctx, `INSERT INTO agent_events (thread_ts, seq, kind, name, outcome, payload) VALUES ($1, 1, 'gate', $2, 'fired', '{}')`, thread, g); err != nil {
			t.Fatal(err)
		}
	}
}

func seedThreaded(t *testing.T, pool *pgxpool.Pool, alert, thread, rca string, parent *int64, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO incidents (alertname, namespace, rca, thread_ts, parent_id, created_at) VALUES ($1, 'ns', $2, $3, $4, $5) RETURNING id`,
		alert, rca, thread, parent, at).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReplayCandidatesCarryEachSignalAndOnlyThreadsWithATrace(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	now := time.Now()
	confirmed := seedThreaded(t, pool, "Confirmed", "1.1", "r", nil, now.Add(-time.Hour))
	seedFeedback(t, pool, confirmed, "U1", now)
	rejected := seedThreaded(t, pool, "Rejected", "2.1", "r", nil, now.Add(-2*time.Hour))
	seedRem(t, pool, rejected, "rejected", "", now)
	notFixed := seedThreaded(t, pool, "NotFixed", "3.1", "r", nil, now.Add(-3*time.Hour))
	seedRem(t, pool, notFixed, "succeeded", "worse", now)
	gated := seedThreaded(t, pool, "Gated", "4.1", "r", nil, now.Add(-4*time.Hour))
	seedThreaded(t, pool, "NoTrace", "5.1", "r", nil, now.Add(-5*time.Hour))
	seedThreaded(t, pool, "Yesterday", "7.1", "r", nil, now.Add(-30*time.Hour))
	seedThreaded(t, pool, "Old", "6.1", "r", nil, now.Add(-40*24*time.Hour))
	seedThreaded(t, pool, "Child", "1.1", "r", &confirmed, now.Add(-30*time.Minute)) // shares the thread, is not a candidate
	seedThreaded(t, pool, "Merged", "1.1", "Merged into #1", nil, now.Add(-20*time.Minute))
	seedRem(t, pool, confirmed, "succeeded", "recovered", now) // a recovered check is no signal
	for _, th := range []string{"1.1", "2.1", "3.1", "4.1", "6.1", "7.1"} {
		seedRun(t, pool, th)
	}
	seedRun(t, pool, "4.1", "unsafe-advice", "deadline", "unsafe-advice", "log-gap") // log-gap is not one of the four signals

	got, err := s.ReplayCandidates(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, c := range got {
		names = append(names, c.Alertname)
	}
	if !slices.Equal(names, []string{"Confirmed", "Rejected", "NotFixed", "Gated", "Yesterday"}) {
		t.Fatalf("newest first, traced top-level incidents of 30 days only: %v", names)
	}
	c, r, n, g := got[0], got[1], got[2], got[3]
	if !c.Confirmed || c.Rejected || c.NotFixed || len(c.Gates) != 0 || c.IncidentID != confirmed || c.ThreadTs != "1.1" || c.Namespace == nil || *c.Namespace != "ns" {
		t.Errorf("confirmed: %+v", c)
	}
	if !r.Rejected || r.Confirmed || r.NotFixed || !n.NotFixed || n.Rejected {
		t.Errorf("rejected %+v, not fixed %+v", r, n)
	}
	if !slices.Equal(g.Gates, []string{"deadline", "unsafe-advice"}) || g.IncidentID != gated {
		t.Errorf("gates, distinct and sorted: %+v", g.Gates)
	}
	if c.Gates == nil || r.Gates == nil {
		t.Error("gates is [], never null")
	}
	if two, err := s.ReplayCandidates(context.Background(), 1); err != nil || len(two) != 4 || two[3].Alertname != "Gated" {
		t.Errorf("days is the window: %d %v", len(two), err)
	}
}

func TestReplayCandidatesNilPoolAndTheTopLevelPredicateIsOneRule(t *testing.T) {
	if got, err := New(nil, cluster0).ReplayCandidates(context.Background(), 30); err != nil || got == nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	// the gate events join incidents by their own copy of the predicate (trace cannot import this package)
	if trace.TopLevel != TopLevel {
		t.Errorf("%q != %q", trace.TopLevel, TopLevel)
	}
}
