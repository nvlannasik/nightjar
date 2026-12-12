package remediation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
)

var appTarget = Target{Namespace: "payments", Name: "payments-api"}

// due makes a check claimable now.
func due(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	exec(t, pool, `UPDATE remediation_checks SET due_at = now() - interval '1 second' WHERE id = $1`, id)
}

func checkID(t *testing.T, pool *pgxpool.Pool, rem int64) int64 {
	t.Helper()
	return scalar[int64](t, pool, `SELECT id FROM remediation_checks WHERE remediation_id = $1`, rem)
}

// checkFixture: a remediation behind an incident of cluster stg, with a scheduled check.
func checkFixture(t *testing.T) (*pgxpool.Pool, *Store, *CheckStore, int64) {
	t.Helper()
	pool := newDB(t)
	s, c := NewStore(pool), NewCheckStore(pool)
	inc := seedIncident(t, pool, "KubePodCrashLooping", sp("payments"), nil)
	rem := seedRem(t, s, &inc, "stg", "t")
	if !c.Schedule(context.Background(), rem, "C1", "1720.99", appTarget, &gitops.PodHealth{Total: 3, Ready: 1, NotReady: 2, Restarts: 47}, 5*time.Minute) {
		t.Fatal("schedule")
	}
	return pool, s, c, rem
}

func TestScheduleCopiesTheIncidentAndTheCluster(t *testing.T) {
	pool, _, c, rem := checkFixture(t)
	ctx := context.Background()
	id := checkID(t, pool, rem)
	if scalar[string](t, pool, `SELECT alertname FROM remediation_checks WHERE id=$1`, id) != "KubePodCrashLooping" ||
		scalar[string](t, pool, `SELECT namespace FROM remediation_checks WHERE id=$1`, id) != "payments" ||
		scalar[string](t, pool, `SELECT cluster FROM remediation_checks WHERE id=$1`, id) != "stg" {
		t.Error("alertname and namespace come from the incident, cluster from the remediation")
	}
	var before gitops.PodHealth
	if err := json.Unmarshal([]byte(scalar[string](t, pool, `SELECT before_state::text FROM remediation_checks WHERE id=$1`, id)), &before); err != nil || before.Restarts != 47 || before.NotReady != 2 {
		t.Errorf("before_state = %+v, %v", before, err)
	}
	if secs := scalar[float64](t, pool, `SELECT extract(epoch FROM due_at - now()) FROM remediation_checks WHERE id=$1`, id); secs < 290 || secs > 300 {
		t.Errorf("due in %vs, want ~300", secs)
	}
	if c.Schedule(ctx, rem, "C1", "1.1", appTarget, nil, time.Minute) {
		t.Error("one check per remediation")
	}
	if c.Schedule(ctx, 424242, "C1", "1.1", appTarget, nil, time.Minute) {
		t.Error("a remediation that does not exist schedules nothing")
	}
}

func TestMentionDrivenCheckHasNoAlert(t *testing.T) {
	pool, s, c, _ := checkFixture(t)
	rem := seedRem(t, s, nil, "", "m")
	if !c.Schedule(context.Background(), rem, "C", "2.2", appTarget, nil, time.Minute) {
		t.Fatal("schedule")
	}
	id := checkID(t, pool, rem)
	if scalar[*string](t, pool, `SELECT alertname FROM remediation_checks WHERE id=$1`, id) != nil || scalar[*string](t, pool, `SELECT before_state::text FROM remediation_checks WHERE id=$1`, id) != nil {
		t.Error("no incident: alertname NULL, the none alert state; no baseline: NULL")
	}
	due(t, pool, id)
	var got Check
	for _, ch := range c.ClaimDue(context.Background(), 5) {
		if ch.ID == id {
			got = ch
		}
	}
	if got.Alertname != "" || got.Cluster != "" || got.Before != nil {
		t.Errorf("claimed = %+v", got)
	}
}

func TestClaimDueMapsTheRowAndLeasesIt(t *testing.T) {
	pool, _, c, rem := checkFixture(t)
	ctx, id := context.Background(), checkID(t, pool, rem)
	if len(c.ClaimDue(ctx, 5)) != 0 {
		t.Fatal("not due yet")
	}
	due(t, pool, id)
	got := c.ClaimDue(ctx, 5)
	if len(got) != 1 {
		t.Fatalf("claimed %d", len(got))
	}
	ch := got[0]
	if ch.ID != id || ch.RemediationID != rem || ch.Channel != "C1" || ch.ThreadTS != "1720.99" || ch.Alertname != "KubePodCrashLooping" || ch.Namespace != "payments" ||
		ch.Target != appTarget || ch.Before == nil || ch.Before.Restarts != 47 || ch.Attempts != 1 || ch.Status != "running" || ch.Cluster != "stg" ||
		ch.Expect != nil || ch.ApplyBy != nil || ch.CreatedAt.IsZero() || MaxAttemptsReached(ch) {
		t.Errorf("claimed = %+v", ch)
	}
	if secs := scalar[float64](t, pool, `SELECT extract(epoch FROM due_at - now()) FROM remediation_checks WHERE id=$1`, id); secs < 170 || secs > 180 {
		t.Errorf("lease = %vs, want ~180", secs)
	}
	if len(c.ClaimDue(ctx, 5)) != 0 {
		t.Error("a leased check is invisible to another poll")
	}
	due(t, pool, id) // the pod that held it died: the lease ran out
	if again := c.ClaimDue(ctx, 5); len(again) != 1 || again[0].Attempts != 2 {
		t.Errorf("a lapsed lease hands the row back, one attempt later: %+v", again)
	}
}

// Deterministic: a check another transaction holds locked is skipped, never waited on.
func TestClaimDueSkipsARowLockedElsewhere(t *testing.T) {
	pool, _, c, rem := checkFixture(t)
	ctx, id := context.Background(), checkID(t, pool, rem)
	due(t, pool, id)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT id FROM remediation_checks WHERE id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if got := c.ClaimDue(short, 5); len(got) != 0 {
		t.Fatalf("a locked row is skipped promptly: %+v", got)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.ClaimDue(ctx, 5); len(got) != 1 {
		t.Fatalf("claimable once released: %d", len(got))
	}
}

func TestClaimDueRespectsTheBatchAndOldestFirst(t *testing.T) {
	pool, s, c, rem := checkFixture(t)
	ctx := context.Background()
	other := seedRem(t, s, nil, "", "o")
	c.Schedule(ctx, other, "C", "3.3", appTarget, nil, time.Minute)
	exec(t, pool, `UPDATE remediation_checks SET due_at = now() - interval '10 minutes' WHERE remediation_id = $1`, other)
	exec(t, pool, `UPDATE remediation_checks SET due_at = now() - interval '1 minute' WHERE remediation_id = $1`, rem)
	if got := c.ClaimDue(ctx, 1); len(got) != 1 || got[0].RemediationID != other {
		t.Fatalf("the oldest due first, one per limit: %+v", got)
	}
}

func TestAwaitingCheckWatchesWithoutSpendingAttempts(t *testing.T) {
	pool := newDB(t)
	s, c, ctx := NewStore(pool), NewCheckStore(pool), context.Background()
	rem := seedRem(t, s, nil, "", "t")
	expect := ApplyExpectation{Fields: []ExpectField{{Field: "replicas", Value: 3.0}}}
	if !c.ScheduleAwaiting(ctx, rem, "C1", "1.1", Target{Namespace: "ns", Name: "app", Kind: "Deployment"}, expect, AwaitPoll, AwaitApply) {
		t.Fatal("schedule")
	}
	id := checkID(t, pool, rem)
	if scalar[string](t, pool, `SELECT status FROM remediation_checks WHERE id=$1`, id) != "awaiting" ||
		scalar[*string](t, pool, `SELECT before_state::text FROM remediation_checks WHERE id=$1`, id) != nil {
		t.Error("awaiting, with no baseline yet")
	}
	if h := scalar[float64](t, pool, `SELECT extract(epoch FROM apply_by - now()) / 3600 FROM remediation_checks WHERE id=$1`, id); h < 23.9 || h > 24 {
		t.Errorf("apply_by in %vh", h)
	}
	if c.ScheduleAwaiting(ctx, rem, "C1", "1.1", Target{}, expect, AwaitPoll, AwaitApply) {
		t.Error("one check per remediation")
	}
	due(t, pool, id)
	for range 3 {
		got := c.ClaimDue(ctx, 5)
		if len(got) != 1 || got[0].Status != "awaiting" || got[0].Attempts != 0 || got[0].Target.Kind != "Deployment" || got[0].ApplyBy == nil || got[0].Expect == nil || got[0].Expect.Fields[0].Field != "replicas" {
			t.Fatalf("an awaiting claim keeps its status and spends no attempt: %+v", got)
		}
		c.WaitMore(ctx, id, AwaitPoll)
		if secs := scalar[float64](t, pool, `SELECT extract(epoch FROM due_at - now()) FROM remediation_checks WHERE id=$1`, id); secs < 50 || secs > 60 {
			t.Fatalf("looks again in %vs, want 60", secs)
		}
		due(t, pool, id)
	}
	if scalar[int](t, pool, `SELECT attempts FROM remediation_checks WHERE id=$1`, id) != 0 {
		t.Error("waiting spends no attempt")
	}
	c.MarkApplied(ctx, id, &gitops.PodHealth{Total: 2, Ready: 2}, 5*time.Minute)
	if scalar[string](t, pool, `SELECT status FROM remediation_checks WHERE id=$1`, id) != "pending" ||
		scalar[int](t, pool, `SELECT (before_state->>'total')::int FROM remediation_checks WHERE id=$1`, id) != 2 {
		t.Error("applied: baseline taken at landing, ordinary verification starts")
	}
	due(t, pool, id)
	if got := c.ClaimDue(ctx, 5); len(got) != 1 || got[0].Status != "running" || got[0].Attempts != 1 {
		t.Fatalf("the ordinary verification spends attempts: %+v", got)
	}
	c.MarkApplied(ctx, id, nil, time.Minute)
	c.WaitMore(ctx, id, AwaitPoll)
	if scalar[string](t, pool, `SELECT status FROM remediation_checks WHERE id=$1`, id) != "running" {
		t.Error("MarkApplied and WaitMore only touch an awaiting check")
	}
}

// An unmerged PR is not a fix that failed: expired with NO verdict, and recall never reads it.
func TestUnmergedPRExpiresWithoutVerdictInStore(t *testing.T) {
	pool := newDB(t)
	s, c, ctx := NewStore(pool), NewCheckStore(pool), context.Background()
	inc := seedIncident(t, pool, "A", sp("ns"), nil)
	rem := seedRem(t, s, &inc, "", "t")
	s.Finish(ctx, rem, true, "https://ghe/pr/9")
	c.ScheduleAwaiting(ctx, rem, "C", "1.1", appTarget, ApplyExpectation{Fields: []ExpectField{{Field: "replicas", Value: 3.0}}}, AwaitPoll, AwaitApply)
	id := checkID(t, pool, rem)
	c.Expire(ctx, id, strings.Repeat("z", 2500))
	if scalar[string](t, pool, `SELECT status FROM remediation_checks WHERE id=$1`, id) != "expired" || scalar[*string](t, pool, `SELECT verdict FROM remediation_checks WHERE id=$1`, id) != nil ||
		scalar[int](t, pool, `SELECT length(detail) FROM remediation_checks WHERE id=$1`, id) != 2000 {
		t.Error("expired, no verdict, detail cut")
	}
	due(t, pool, id)
	if len(c.ClaimDue(ctx, 5)) != 0 {
		t.Error("an expired check is never claimed again")
	}
	rows := s.RecallForAlert(ctx, "A", sp("ns"), 3, nil)
	if len(rows) != 1 || rows[0].Verdict != "" {
		t.Fatalf("recall = %+v", rows)
	}
	if got := renderRecall(map[string]string{"alertname": "A"}, rows); !strings.Contains(got, "(PR: https://ghe/pr/9) → never verified") || strings.Contains(got, "NOT fix") {
		t.Errorf("an unmerged PR reads as never verified, not as a failed fix:\n%s", got)
	}
}

func TestCompleteAndAbandonRecordTheVerdict(t *testing.T) {
	pool, _, c, rem := checkFixture(t)
	ctx, id := context.Background(), checkID(t, pool, rem)
	c.Complete(ctx, id, Recovered, "all clear")
	if scalar[string](t, pool, `SELECT status FROM remediation_checks WHERE id=$1`, id) != "done" || scalar[string](t, pool, `SELECT verdict FROM remediation_checks WHERE id=$1`, id) != "recovered" ||
		scalar[string](t, pool, `SELECT detail FROM remediation_checks WHERE id=$1`, id) != "all clear" || scalar[*time.Time](t, pool, `SELECT checked_at FROM remediation_checks WHERE id=$1`, id) == nil {
		t.Error("complete")
	}
	c.Abandon(ctx, id, strings.Repeat("d", 3000))
	if scalar[string](t, pool, `SELECT status FROM remediation_checks WHERE id=$1`, id) != "abandoned" || scalar[string](t, pool, `SELECT verdict FROM remediation_checks WHERE id=$1`, id) != "inconclusive" ||
		scalar[int](t, pool, `SELECT length(detail) FROM remediation_checks WHERE id=$1`, id) != 2000 {
		t.Error("abandon still gets a verdict row, detail cut to 2000")
	}
	due(t, pool, id)
	if len(c.ClaimDue(ctx, 5)) != 0 {
		t.Error("a finished check is not claimed")
	}
}
