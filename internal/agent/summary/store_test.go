package summary

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}

// insert is one incident row; ago is its age in days.
func insert(t *testing.T, pool *pgxpool.Pool, ago int, rca string, parent *int64) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(),
		`INSERT INTO incidents (alertname, namespace, rca, parent_id, created_at) VALUES ('PodCrashLooping', 'shop', $1, $2, now() - make_interval(days => $3)) RETURNING id`,
		rca, parent, ago).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func read(t *testing.T, pool *pgxpool.Pool, id int64) (headline *string, cause *int64) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT headline, cause_id FROM incidents WHERE id = $1`, id).Scan(&headline, &cause); err != nil {
		t.Fatal(err)
	}
	return
}

func TestSaveMakesALabelARowOnceAndReplacesOnASecondSave(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	s := NewStore(pool)
	a, b := insert(t, pool, 0, "x", nil), insert(t, pool, 0, "x", nil)
	if err := s.Save(ctx, a, Summary{Headline: "orders-api runs out of memory", CauseLabel: "orders-api memory limit"}); err != nil {
		t.Fatal(err)
	}
	// the same words in another case, with spaces at the ends, are that cause
	if err := s.Save(ctx, b, Summary{Headline: "again", CauseLabel: "  Orders-API Memory Limit "}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM causes`).Scan(&n)
	_, ca := read(t, pool, a)
	_, cb := read(t, pool, b)
	if n != 1 || ca == nil || cb == nil || *ca != *cb {
		t.Fatalf("causes %d, a %v, b %v", n, ca, cb)
	}
	// a second save replaces both, also with nothing
	if err := s.Save(ctx, a, Summary{Headline: "node-b is full"}); err != nil {
		t.Fatal(err)
	}
	if h, c := read(t, pool, a); h == nil || *h != "node-b is full" || c != nil {
		t.Fatalf("headline %v cause %v", h, c)
	}
}

func TestSaveRacingOnOneLabelGivesOneRow(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	s := NewStore(pool)
	ids := make([]int64, 8)
	for i := range ids {
		ids[i] = insert(t, pool, 0, "x", nil)
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Save(ctx, id, Summary{CauseLabel: "TLS certificate expired"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM causes`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d causes", n)
	}
}

func TestSaveOnAGoneIncidentLeavesNoCause(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	err := NewStore(pool).Save(ctx, 999, Summary{Headline: "h", CauseLabel: "orphan"})
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM causes`).Scan(&n)
	if !errors.Is(err, ErrGone) || n != 0 {
		t.Fatalf("err %v, causes %d", err, n)
	}
}

func TestRecentIsTheLastDaysByLastUseAndMissingIsTopLevelWithNeither(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	s := NewStore(pool)
	old, mid, fresh := insert(t, pool, 40, "x", nil), insert(t, pool, 10, "x", nil), insert(t, pool, 1, "x", nil)
	child := insert(t, pool, 1, "Merged into 1", &fresh)
	unsummarised := insert(t, pool, 2, "x", nil)
	for id, label := range map[int64]string{old: "ancient", mid: "older", fresh: "newer"} {
		if err := s.Save(ctx, id, Summary{CauseLabel: label}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Recent(ctx, 30, 20)
	if err != nil || len(got) != 2 || got[0].Label != "newer" || got[1].Label != "older" {
		t.Fatalf("%v %v", got, err)
	}
	if one, _ := s.Recent(ctx, 30, 1); len(one) != 1 {
		t.Fatalf("limit: %v", one)
	}
	miss, err := s.Missing(ctx, 30)
	if err != nil || len(miss) != 1 || miss[0] != unsummarised {
		t.Fatalf("missing %v %v (child %d)", miss, err, child)
	}
}
