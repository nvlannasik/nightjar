package vm

import (
	"context"
	"sync"
	"testing"
	"time"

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

func count(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNilPoolStoreIsInert(t *testing.T) {
	s, ctx := NewStore(nil), context.Background()
	if err := s.Heartbeat(ctx, "h", nil, "1", nil, HostPlace{}); err != nil {
		t.Error(err)
	}
	if a, err := s.Claim(ctx, "h"); a != nil || err != nil {
		t.Error("claim")
	}
	if _, ok, err := s.Registered(ctx, "h"); ok || err != nil {
		t.Error("registered")
	}
	if h, err := s.History(ctx, "h", 1); h != nil || err != nil {
		t.Error("history")
	}
	if c, err := s.ClaimSilent(ctx, 5); c != nil || err != nil {
		t.Error("silent")
	}
	if c, err := s.ClaimRecovered(ctx); c != nil || err != nil {
		t.Error("recovered")
	}
	if _, ok, err := s.Enqueue(ctx, "h", "u", nil); ok || err != nil {
		t.Error("enqueue")
	}
	if _, ok, err := s.EnqueueRead(ctx, "h", "u", ReadParams{Lines: 1}); ok || err != nil {
		t.Error("enqueueRead")
	}
	if _, ok, err := s.Finish(ctx, 1, "h", StatusFailed, nil); ok || err != nil {
		t.Error("finish")
	}
}

func TestClaimTakesOneOfThisHostAndFinishIsScoped(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	rem := int64(12)
	id, _, err := s.Enqueue(ctx, "vm-a", "nginx.service", &rem)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Enqueue(ctx, "vm-b", "other.service", nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.Claim(ctx, "vm-a")
	if err != nil || got == nil || got.ID != id || got.Unit != "nginx.service" || got.Action != "restart" || got.Params != nil {
		t.Fatalf("claim = %+v, %v", got, err)
	}
	if again, _ := s.Claim(ctx, "vm-a"); again != nil {
		t.Error("a claimed action is never handed out again")
	}
	if _, ok, _ := s.Finish(ctx, id, "vm-b", StatusSucceeded, map[string]any{"exitCode": 0}); ok {
		t.Error("another host cannot finish it")
	}
	r, ok, err := s.Finish(ctx, id, "vm-a", StatusSucceeded, map[string]any{"exitCode": 0})
	if err != nil || !ok || r == nil || *r != 12 {
		t.Fatalf("finish = %v %v %v", r, ok, err)
	}
	if _, ok, _ := s.Finish(ctx, id, "vm-a", StatusSucceeded, map[string]any{}); ok {
		t.Error("finished once")
	}
	rows, _ := s.RecentActions(ctx, 30)
	if len(rows) != 2 || rows[1].ID != id || rows[1].Status != "succeeded" || rows[1].ExitCode == nil || *rows[1].ExitCode != 0 || rows[1].FinishedAt == nil {
		t.Errorf("recent = %+v", rows)
	}
}

func TestClaimExpiresStaleAndNeverRunsThem(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	old, _, _ := s.Enqueue(ctx, "vm-a", "old.service", nil)
	exec(t, pool, `UPDATE vm_actions SET created_at = now() - interval '16 minutes' WHERE id = $1`, old)
	fresh, _, _ := s.Enqueue(ctx, "vm-a", "new.service", nil)
	got, err := s.Claim(ctx, "vm-a")
	if err != nil || got == nil || got.ID != fresh {
		t.Fatalf("claim = %+v, %v", got, err)
	}
	if st, _, _, _ := s.ActionResult(ctx, old); st != "expired" {
		t.Errorf("old = %s", st)
	}
	// Just inside the bound still runs; the boundary is the same one the expiry uses.
	inside, _, _ := s.Enqueue(ctx, "vm-a", "edge.service", nil)
	exec(t, pool, `UPDATE vm_actions SET created_at = now() - interval '14 minutes 50 seconds' WHERE id = $1`, inside)
	if got, _ := s.Claim(ctx, "vm-a"); got == nil || got.ID != inside {
		t.Errorf("14m50s is still claimable: %+v", got)
	}
}

func TestClaimIsOnceAcrossReplicas(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	other, err := pgxpool.New(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	a, b := NewStore(pool), NewStore(other)
	id, _, _ := a.Enqueue(ctx, "vm-a", "nginx.service", nil)
	for round := 0; round < 2; round++ {
		if round == 1 { // a second row, so a lost race in round 0 cannot hide behind an empty queue
			id, _, _ = a.Enqueue(ctx, "vm-a", "again.service", nil)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var mu sync.Mutex
		var won []int64
		for _, s := range []*Store{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if got, err := s.Claim(ctx, "vm-a"); err == nil && got != nil {
					mu.Lock()
					won = append(won, got.ID)
					mu.Unlock()
				}
			}()
		}
		close(start)
		wg.Wait()
		if len(won) != 1 || won[0] != id {
			t.Fatalf("round %d: winners = %v, want exactly [%d]", round, won, id)
		}
	}
}

func TestJournalReadCarriesClampedParams(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id, ok, err := s.EnqueueRead(ctx, "master3-vm", "kubelet.service", ReadParams{Lines: 100, SinceMinutes: 30})
	if err != nil || !ok {
		t.Fatal(err)
	}
	got, _ := s.Claim(ctx, "master3-vm")
	if got == nil || got.ID != id || got.Action != "journal" || got.Params["lines"] != float64(100) || got.Params["sinceMinutes"] != float64(30) {
		t.Fatalf("claim = %+v", got)
	}
	big, _, _ := s.EnqueueRead(ctx, "master3-vm", "kubelet.service", ReadParams{Lines: 9000, SinceMinutes: 99999})
	got, _ = s.Claim(ctx, "master3-vm")
	if got == nil || got.ID != big || got.Params["lines"] != float64(500) || got.Params["sinceMinutes"] != float64(1440) {
		t.Fatalf("clamped claim = %+v", got)
	}
	open, _, _ := s.EnqueueRead(ctx, "master3-vm", "kubelet.service", ReadParams{Lines: 5})
	got, _ = s.Claim(ctx, "master3-vm")
	if _, has := got.Params["sinceMinutes"]; got.ID != open || has {
		t.Errorf("no time bound = %+v", got)
	}
	if _, _, err := s.Finish(ctx, id, "master3-vm", StatusSucceeded, map[string]any{"journal": "x"}); err != nil {
		t.Fatal(err)
	}
	st, res, ok, _ := s.ActionResult(ctx, id)
	if !ok || st != "succeeded" || res["journal"] != "x" {
		t.Errorf("result = %s %v", st, res)
	}
	if _, _, ok, _ := s.ActionResult(ctx, 999999); ok {
		t.Error("unknown id")
	}
}

func TestExpireActionOnlyWhilePending(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id, _, _ := s.EnqueueRead(ctx, "h", "u", ReadParams{Lines: 1})
	if err := s.ExpireAction(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Claim(ctx, "h"); got != nil {
		t.Error("an expired read is never claimed")
	}
	claimed, _, _ := s.Enqueue(ctx, "h", "u", nil)
	_, _ = s.Claim(ctx, "h")
	_ = s.ExpireAction(ctx, claimed)
	if st, _, _, _ := s.ActionResult(ctx, claimed); st != "claimed" {
		t.Errorf("a claimed action is not expired: %s", st)
	}
}

func TestHeartbeatKeepsLastSnapshotAndPlace(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	snap := map[string]any{"memory": map[string]any{"totalBytes": 10.0, "availableBytes": 4.0}}
	if err := s.Heartbeat(ctx, "stg.worker1", []string{"a.service"}, "4", snap, HostPlace{Cluster: ptr("stg"), Node: ptr("worker1")}); err != nil {
		t.Fatal(err)
	}
	if err := s.Heartbeat(ctx, "stg.worker1", nil, "2", nil, HostPlace{}); err != nil {
		t.Fatal(err)
	}
	hosts, err := s.Hosts(ctx)
	if err != nil || len(hosts) != 1 {
		t.Fatal(hosts, err)
	}
	h := hosts[0]
	if h.Snapshot == nil || h.SnapshotAgeSeconds == nil || h.Cluster != nil || h.Node != nil || *h.Version != "2" || len(h.Units) != 0 {
		t.Errorf("a snapshot-less heartbeat keeps the snapshot, overwrites place: %+v", h)
	}
	if h.Snapshot["memory"].(map[string]any)["totalBytes"] != 10.0 {
		t.Errorf("snapshot = %v", h.Snapshot)
	}
	if _, ok, _ := s.Registered(ctx, "stg.worker1"); !ok {
		t.Error("registered after a heartbeat")
	}
	exec(t, pool, `UPDATE vm_hosts SET last_seen = now() - interval '6 minutes'`)
	if _, ok, _ := s.Registered(ctx, "stg.worker1"); ok {
		t.Error("not registered after 5 minutes")
	}
	if r, _ := s.RegisteredHosts(ctx); len(r) != 0 {
		t.Error("no live hosts")
	}
}

func TestHistoryPointSpacingAndPrune(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	snap := map[string]any{"memory": map[string]any{"totalBytes": 10.0, "availableBytes": 4.0}, "load": []any{1.5}}
	hb := func(host string) {
		t.Helper()
		if err := s.Heartbeat(ctx, host, nil, "3", snap, HostPlace{}); err != nil {
			t.Fatal(err)
		}
	}
	hb("m3")
	hb("m3")
	if n := count(t, pool, `SELECT count(*)::int FROM vm_host_history WHERE host = 'm3'`); n != 1 {
		t.Fatalf("a point inside 290 s is skipped: %d", n)
	}
	exec(t, pool, `UPDATE vm_host_history SET at = now() - interval '280 seconds'`)
	hb("m3")
	if n := count(t, pool, `SELECT count(*)::int FROM vm_host_history`); n != 1 {
		t.Fatalf("280 s old still blocks: %d", n)
	}
	exec(t, pool, `UPDATE vm_host_history SET at = now() - interval '300 seconds'`)
	exec(t, pool, `INSERT INTO vm_host_history (host, at, point) VALUES ('m3', now() - interval '8 days', '{}'), ('other', now() - interval '8 days', '{}')`)
	hb("m3")
	if n := count(t, pool, `SELECT count(*)::int FROM vm_host_history WHERE host = 'm3'`); n != 2 {
		t.Fatalf("300 s writes a point and prunes this host's 8-day-old one: %d", n)
	}
	if n := count(t, pool, `SELECT count(*)::int FROM vm_host_history WHERE host = 'other'`); n != 1 {
		t.Errorf("another host's history is not pruned: %d", n)
	}
	pts, err := s.History(ctx, "m3", 24)
	if err != nil || len(pts) != 2 || !pts[0].At.Before(pts[1].At) || pts[1].Point.MemTotal == nil || *pts[1].Point.MemTotal != 10 {
		t.Errorf("history = %+v, %v", pts, err)
	}
	hb2 := NewStore(pool)
	if err := hb2.Heartbeat(ctx, "old", nil, "2", nil, HostPlace{}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*)::int FROM vm_host_history WHERE host = 'old'`); n != 0 {
		t.Error("no snapshot, no history")
	}
}

func TestFailedHistoryWriteNeverFailsHeartbeat(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	exec(t, pool, `DROP TABLE vm_host_history`)
	err := NewStore(pool).Heartbeat(ctx, "m3", nil, "3", map[string]any{"load": []any{1.0}, "memory": map[string]any{"totalBytes": 1.0}}, HostPlace{})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*)::int FROM vm_hosts WHERE snapshot IS NOT NULL`); n != 1 {
		t.Error("the latest snapshot is stored")
	}
}

func TestSnapshotCandidatesMatchNodeOrName(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	snap := map[string]any{"load": []any{1.0}}
	_ = s.Heartbeat(ctx, "worker1", nil, "4", snap, HostPlace{Cluster: ptr("dev"), Node: ptr("worker1")})
	_ = s.Heartbeat(ctx, "stg.worker1", nil, "4", snap, HostPlace{Cluster: ptr("stg"), Node: ptr("worker1")})
	_ = s.Heartbeat(ctx, "vm-a", nil, "2", nil, HostPlace{})
	_ = s.Heartbeat(ctx, "elsewhere", nil, "4", nil, HostPlace{Node: ptr("n9")})
	c, err := s.SnapshotCandidates(ctx, "worker1")
	if err != nil || len(c) != 2 || c[0].Name != "stg.worker1" || c[1].Name != "worker1" || c[0].AgeSeconds == nil || *c[0].Version != "4" || *c[0].Cluster != "stg" {
		t.Fatalf("worker1 = %+v, %v", c, err)
	}
	c, _ = s.SnapshotCandidates(ctx, "vm-a")
	if len(c) != 1 || c[0].Snapshot != nil || c[0].AgeSeconds != nil || c[0].Cluster != nil {
		t.Errorf("a host with no place or snapshot = %+v", c)
	}
}

func TestSilenceClaimAnnounceRecover(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	_ = s.Heartbeat(ctx, "master2-vm", nil, "3", map[string]any{"load": []any{1.0}}, HostPlace{})
	_ = s.Heartbeat(ctx, "alive", nil, "3", nil, HostPlace{})
	exec(t, pool, `UPDATE vm_hosts SET last_seen = now() - interval '6 minutes' WHERE name = 'master2-vm'`)
	got, err := s.ClaimSilent(ctx, 5)
	if err != nil || len(got) != 1 || got[0].Name != "master2-vm" || got[0].Snapshot == nil || got[0].Cluster != nil {
		t.Fatalf("silent = %+v, %v", got, err)
	}
	if again, _ := s.ClaimSilent(ctx, 5); len(again) != 0 {
		t.Error("claimed once")
	}
	_ = s.UnclaimSilent(ctx, []string{"master2-vm"})
	if again, _ := s.ClaimSilent(ctx, 5); len(again) != 1 {
		t.Error("an unclaimed host is claimable again")
	}
	_ = s.SilenceAnnounced(ctx, []string{"master2-vm"}, "C1", "170.1")
	_ = s.UnclaimSilent(ctx, []string{"master2-vm"}) // announced: the claim stays
	if again, _ := s.ClaimSilent(ctx, 5); len(again) != 0 {
		t.Error("an announced silence is not given back")
	}
	if r, _ := s.ClaimRecovered(ctx); len(r) != 0 {
		t.Error("still silent")
	}
	_ = s.Heartbeat(ctx, "master2-vm", nil, "3", nil, HostPlace{})
	rec, err := s.ClaimRecovered(ctx)
	if err != nil || len(rec) != 1 || rec[0].Name != "master2-vm" || *rec[0].Channel != "C1" || *rec[0].TS != "170.1" || rec[0].SilentSince.After(time.Now()) {
		t.Fatalf("recovered = %+v, %v", rec, err)
	}
	if again, _ := s.ClaimRecovered(ctx); len(again) != 0 {
		t.Error("recovery is claimed once")
	}
}

func ptr(s string) *string { return &s }

// Deterministic: a row another transaction holds locked is skipped, never waited on. A claim written
// as SELECT-then-UPDATE (or without SKIP LOCKED) blocks on the lock and times out here.
func TestClaimSkipsARowLockedElsewhere(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id, _, _ := s.Enqueue(ctx, "vm-a", "nginx.service", nil)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked int64
	if err := tx.QueryRow(ctx, `SELECT id FROM vm_actions WHERE id = $1 FOR UPDATE`, id).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	got, err := s.Claim(short, "vm-a")
	if err != nil || got != nil {
		t.Fatalf("a locked row is skipped promptly, not waited on: %+v, %v", got, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Claim(ctx, "vm-a"); err != nil || got == nil || got.ID != id {
		t.Fatalf("after the lock is released the row is claimable: %+v, %v", got, err)
	}
}

func TestClaimedRowIsNeverClaimedAgain(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id, _, _ := s.Enqueue(ctx, "vm-a", "nginx.service", nil)
	if got, _ := s.Claim(ctx, "vm-a"); got == nil || got.ID != id {
		t.Fatal("first claim wins")
	}
	if got, err := NewStore(pool).Claim(ctx, "vm-a"); got != nil || err != nil {
		t.Fatalf("a committed claim is final: %+v, %v", got, err)
	}
}

func TestRecentActionsAreRestartsOnlyNotTheAgentsOwnJournalReads(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	if _, _, err := s.EnqueueRead(ctx, "vm-a", "kubelet.service", ReadParams{Lines: 10}); err != nil {
		t.Fatal(err)
	}
	id, _, _ := s.Enqueue(ctx, "vm-a", "nginx.service", nil)
	if _, _, err := s.EnqueueRead(ctx, "vm-a", "etcd.service", ReadParams{Lines: 10}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.RecentActions(ctx, 30)
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Action != "restart" {
		t.Errorf("%+v %v", rows, err)
	}
}
