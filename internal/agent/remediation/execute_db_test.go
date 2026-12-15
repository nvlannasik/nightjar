package remediation

import (
	"context"
	"sync"
	"testing"
	"time"
)

// The same two pins against the real tables (CI only: they need Postgres).
func TestApproveTwiceExecutesOnceDB(t *testing.T) {
	pool := newDB(t)
	s := NewStore(pool)
	ctx := context.Background()
	tools := &xTools{replies: map[string]any{"k8s_rollout_restart": "restarted"}}
	mk := func() *Remediator { return newExec(tools, s, NewCheckStore(pool), nil, nil, time.Now()) }

	id := seedRem(t, s, nil, "", "k8s_rollout_restart:default/web")
	var wg sync.WaitGroup
	var mu sync.Mutex
	var texts []string
	// Deterministic overlap: a second connection holds the row; both clicks queue behind it.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // a Fatal below must not leave both clicks blocked on the lock
	if _, err := tx.Exec(ctx, `SELECT 1 FROM remediations WHERE id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r := mk()
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := r.Execute(ctx, id, "U1")
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			texts = append(texts, out.Text)
			mu.Unlock()
		}()
	}
	deadline := time.Now().Add(10 * time.Second)
	for scalar[int](t, pool, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE 'UPDATE remediations SET status = ''executing''%'`) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("both clicks should be queued behind the row lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if len(tools.calls) != 1 {
		t.Fatalf("%d write calls, want 1 (%q)", len(tools.calls), texts)
	}
	if texts[0] != textTaken && texts[1] != textTaken {
		t.Fatalf("no second-click reply: %q", texts)
	}

	swept := seedRem(t, s, nil, "", "a:default/one")
	late := seedRem(t, s, nil, "", "a:default/two")
	ago(t, pool, swept, "16 minutes")
	ago(t, pool, late, "16 minutes")
	if got := s.ExpireStale(ctx); len(got) < 2 {
		t.Fatalf("swept %d", len(got))
	}
	exec(t, pool, `UPDATE remediations SET status='proposed' WHERE id=$1`, late) // a card the sweep missed
	if out, _ := mk().Execute(ctx, swept, "U1"); out.Text != textTaken {
		t.Fatalf("swept card: %q", out.Text)
	}
	if out, _ := mk().Execute(ctx, late, "U1"); out.Text != textExpired {
		t.Fatalf("late click: %q", out.Text)
	}
	if len(tools.calls) != 1 {
		t.Fatalf("an expired card executed: %v", tools.calls)
	}
}

func TestUnmergedPRPollerDB(t *testing.T) {
	pool := newDB(t)
	s, cs := NewStore(pool), NewCheckStore(pool)
	ctx := context.Background()
	inc := seedIncident(t, pool, "A", sp("ns"), nil)
	rem := seedRem(t, s, &inc, "", "k8s_set_image:ns/app")
	exec(t, pool, `UPDATE remediations SET params = params || '{"summary":"s"}'::jsonb WHERE id=$1`, rem)
	s.Finish(ctx, rem, true, "https://ghe/pr/1")
	tg := Target{Namespace: "ns", Name: "app", Kind: "Deployment"}
	exp := ApplyExpectation{Fields: []ExpectField{{Field: "app.image", Value: "repo:v2"}}}
	if !cs.ScheduleAwaiting(ctx, rem, "C", "1.1", tg, exp, AwaitPoll, AwaitApply) {
		t.Fatal("schedule")
	}
	id := checkID(t, pool, rem)
	tools := &xTools{replies: map[string]any{"k8s_get_resource": oldDeploy}}
	offset := time.Duration(0)
	r := newExec(tools, s, cs, nil, nil, time.Now())
	r.Now = func() time.Time { return time.Now().Add(offset) }

	due(t, pool, id)
	if p := r.RunDueChecks(ctx).Posts; len(p) != 0 {
		t.Fatalf("posts %v", p)
	}
	if scalar[int](t, pool, `SELECT attempts FROM remediation_checks WHERE id=$1`, id) != 0 ||
		scalar[string](t, pool, `SELECT status FROM remediation_checks WHERE id=$1`, id) != "awaiting" {
		t.Fatal("an unmerged PR spent an attempt or left awaiting")
	}
	offset = AwaitApply + time.Hour
	due(t, pool, id)
	if p := r.RunDueChecks(ctx).Posts; len(p) != 1 {
		t.Fatalf("posts %v", p)
	}
	if scalar[string](t, pool, `SELECT status FROM remediation_checks WHERE id=$1`, id) != "expired" ||
		scalar[bool](t, pool, `SELECT verdict IS NULL FROM remediation_checks WHERE id=$1`, id) != true {
		t.Fatal("expired with no verdict expected")
	}
	rows := s.RecallForAlert(ctx, "A", sp("ns"), 3, nil)
	if len(rows) != 1 || rows[0].Verdict != "" {
		t.Fatalf("recall %+v", rows)
	}
}
