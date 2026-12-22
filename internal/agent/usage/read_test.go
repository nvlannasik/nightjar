package usage

import (
	"context"
	"testing"

	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

func TestForIncident(t *testing.T) {
	pool := dbtest.NewDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	var inc int64
	if err := pool.QueryRow(ctx, `INSERT INTO incidents (alertname, rca) VALUES ('A', '') RETURNING id`).Scan(&inc); err != nil {
		t.Fatal(err)
	}
	// by incident id, by thread, NULL backend and model, and another thread that only looks alike
	seed := func(sql string, args ...any) {
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO llm_usage (incident_id, thread_ts, backend, model, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens) VALUES ($1, '17.1', 'heavy', 'm1', 10, 5, 2, 1)`, inc)
	seed(`INSERT INTO llm_usage (thread_ts, backend, model, input_tokens, output_tokens, cache_read_tokens) VALUES ('17.1', 'heavy', 'm1', 20, 6, 3)`)
	seed(`INSERT INTO llm_usage (thread_ts, input_tokens) VALUES ('17.1', 7)`)
	seed(`INSERT INTO llm_usage (thread_ts, backend, model, input_tokens) VALUES ('17.10', 'heavy', 'm1', 999)`)
	got, err := New(pool).ForIncident(ctx, inc, "17.1")
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if got[0] != (Line{"heavy", "m1", 2, 30, 11, 5, 1}) || got[1] != (Line{"unknown", "unknown", 1, 7, 0, 0, 0}) {
		t.Errorf("%+v", got)
	}
	if none, err := New(pool).ForIncident(ctx, inc+1, ""); err != nil || none == nil || len(none) != 0 {
		t.Errorf("%v %v", none, err)
	}
}
