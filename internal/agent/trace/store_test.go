package trace

import (
	"context"
	"fmt"
	"strings"
	"testing"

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

func count(t *testing.T, pool *pgxpool.Pool, where string) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM agent_events WHERE "+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNilPoolStoreIsNoOp(t *testing.T) {
	if err := NewStore(nil).Insert(context.Background(), []Row{{ThreadTs: "1"}}); err != nil {
		t.Fatal(err)
	}
	if NewStore(nil).Prune(context.Background()) != 0 {
		t.Fatal("prune")
	}
}

func TestStoreInsertsInChunks(t *testing.T) {
	pool := newDB(t)
	rows := make([]Row, InsertChunk+1)
	for i := range rows {
		n := "k8s_list_pods"
		rows[i] = Row{ThreadTs: "1.1", Seq: i, Kind: "tool", Name: &n, Payload: map[string]any{"run": "r", "result": "[]"}}
	}
	if err := NewStore(pool).Insert(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "thread_ts='1.1' AND payload->>'result'='[]'"); n != InsertChunk+1 {
		t.Fatalf("rows %d", n)
	}
}

func TestClosedPoolInsertReturnsError(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/x")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	if NewStore(pool).Insert(context.Background(), []Row{{ThreadTs: "1", Kind: "start", Payload: map[string]any{}}}) == nil {
		t.Fatal("want error")
	}
}

func TestRecorderCleansJSONBHostileText(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	r := New(NewStore(pool), "prod", "abc")
	r.Start("7.7", map[string]any{"issue": "nul\x00here"})
	r.Tool("7.7", "loki", map[string]any{"q": "a\x00b"}, "x\x00y\xff\xfez"+strings.Repeat("é", 10), nil, 1)
	r.Gate(ctx, "7.7", "injection", "stripped", "d\x00\xc3", nil)
	r.End("7.7", map[string]any{"answer": "\x00"})
	r.Finish(ctx, "7.7")
	if n := count(t, pool, "thread_ts='7.7'"); n != 4 {
		t.Fatalf("the whole batch must land: %d rows", n)
	}
	var res string
	if err := pool.QueryRow(ctx, "SELECT payload->>'result' FROM agent_events WHERE kind='tool'").Scan(&res); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res, "xy��z") {
		t.Fatalf("%q", res)
	}
}

func TestPruneRetention(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	for i, c := range []struct {
		kind string
		days int
	}{{"tool", 31}, {"tool", 29}, {"gate", 31}, {"gate", 181}} {
		if _, err := pool.Exec(ctx, `INSERT INTO agent_events (thread_ts, seq, kind, payload, created_at) VALUES ($1, 0, $2, '{}', now() - make_interval(days => $3))`,
			fmt.Sprint(i), c.kind, c.days); err != nil {
			t.Fatal(err)
		}
	}
	s := NewStore(pool)
	if n := s.Prune(ctx); n != 2 {
		t.Fatalf("deleted %d", n)
	}
	if n := count(t, pool, "true"); n != 2 {
		t.Fatalf("left %d", n)
	}
	if s.Prune(ctx) != 0 {
		t.Fatal("a second prune within the hour must not run")
	}
}
