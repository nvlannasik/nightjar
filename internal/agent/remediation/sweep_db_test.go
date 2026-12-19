package remediation

import (
	"context"
	"sync"
	"testing"
	"time"
)

// Review Focus 4. Deterministic like TestClaimForExecutionIsOnce: a second connection holds the row
// lock while two sweepers queue behind it; the single guarded UPDATE re-checks its WHERE after the
// lock, so one sweeps and the other finds nothing.
func TestStuckExecutingIsSweptOnce(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	stuck, fresh := seedRem(t, s, nil, "stg", "t-stuck"), seedRem(t, s, nil, "", "t-fresh")
	for _, id := range []int64{stuck, fresh} {
		if r, err := s.ClaimForExecution(ctx, id, "U"); err != nil || r.Kind != ClaimWon {
			t.Fatal(r, err)
		}
	}
	s.RecordCard(ctx, stuck, "C1", "9.9", "1.1")
	exec(t, pool, `UPDATE remediations SET executed_at = now() - interval '20 minutes' WHERE id = $1`, stuck)
	exec(t, pool, `UPDATE remediations SET executed_at = now() - interval '1 minute' WHERE id = $1`, fresh)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT id FROM remediations WHERE id = $1 FOR UPDATE`, stuck); err != nil {
		t.Fatal(err)
	}
	got, errs := make([][]Swept, 2), make([]error, 2)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = NewStore(pool).SweepExecuting(ctx, SweepAfter)
		}()
	}
	deadline := time.Now().Add(10 * time.Second)
	for scalar[int](t, pool, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE 'UPDATE remediations SET status = ''failed''%'`) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("both sweeps should be queued behind the row lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	var all []Swept
	for _, g := range got {
		all = append(all, g...)
	}
	// one swept row = one thread note: the tick posts one note per Swept
	if len(all) != 1 {
		t.Fatalf("two concurrent sweeps returned %d rows, want exactly 1: %+v", len(all), all)
	}
	want := Swept{ID: stuck, Channel: "C1", TS: "9.9", ThreadTS: "1.1", Summary: "restart t-stuck", Cluster: "stg"}
	if all[0] != want {
		t.Errorf("swept = %+v, want %+v", all[0], want)
	}
	if st, res := scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, stuck), scalar[string](t, pool, `SELECT result FROM remediations WHERE id=$1`, stuck); st != "failed" || res != SweptResult {
		t.Errorf("stuck row = %q / %q", st, res)
	}
	if scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, fresh) != "executing" {
		t.Error("a fresh executing row is untouched")
	}
	if r, _ := s.ClaimForExecution(ctx, stuck, "U2"); r.Kind == ClaimWon {
		t.Error("a swept row must never be re-executed")
	}
	// the tick's sweep: nothing left, and the fresh row still waits
	if tk := newExec(&xTools{}, s, NewCheckStore(pool), nil, nil, time.Now()).RunDueChecks(ctx); len(tk.Swept) != 0 {
		t.Errorf("second pass swept %+v", tk.Swept)
	}
}
