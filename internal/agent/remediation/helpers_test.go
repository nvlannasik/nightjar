package remediation

import (
	"context"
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

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func scalar[T any](t *testing.T, pool *pgxpool.Pool, sql string, args ...any) (v T) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func sp(s string) *string { return &s }

// seedIncident is an incident row; a nil cluster is a NULL one (reads as local).
func seedIncident(t *testing.T, pool *pgxpool.Pool, alertname string, ns *string, cluster *string) int64 {
	t.Helper()
	return scalar[int64](t, pool, `INSERT INTO incidents (alertname, namespace, rca, cluster) VALUES ($1, $2, 'rca', $3) RETURNING id`, alertname, ns, cluster)
}

// seedRem proposes a card through the store; incident nil = a mention-driven one.
func seedRem(t *testing.T, s *Store, incident *int64, cluster, target string) int64 {
	t.Helper()
	id, res := s.Propose(context.Background(), incident, "k8s_rollout_restart", map[string]any{"target": target, "summary": "restart " + target}, cluster)
	if res != ProposeStored {
		t.Fatalf("propose = %v", res)
	}
	return id
}

// ago moves a card's creation into the past.
func ago(t *testing.T, pool *pgxpool.Pool, id int64, interval string) {
	t.Helper()
	exec(t, pool, `UPDATE remediations SET created_at = now() - $2::interval WHERE id = $1`, id, interval)
}
