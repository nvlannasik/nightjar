package intake

import (
	"context"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

var _ Store = (*incidents.Store)(nil)

// 3a wiring (real SQL): dev and stg share alertnames. An unlabelled resolve closes the NULL-cluster
// row (NULL reads as the local cluster), and a stg resolve closes only the stg row.
func TestResolveIsScopedToTheAlertsCluster(t *testing.T) {
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	reg := cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}
	st := incidents.New(pool, reg)
	base := map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system"}
	stg := map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system", "cluster": "stg"}
	// In this order, so stg is the NEWEST row: an unscoped unlabelled resolve (ORDER BY created_at
	// DESC LIMIT 1) would close stg, and this test fails on it every time. Separate statements,
	// so the created_at values differ.
	for _, row := range []struct {
		labels map[string]string
		ts     string
	}{{base, "null.1"}, {stg, "stg.1"}} {
		if _, err := st.Store(ctx, incidents.Incident{Labels: row.labels, RCA: "rca", Channel: "C1", ThreadTs: row.ts}); err != nil {
			t.Fatal(err)
		}
	}
	w := newWorld(t, withReg(reg))
	r := w.router()
	r.Store = st

	// Both rows are open. An UNSCOPED unlabelled resolve would close the newest of the two (stg).
	r.HandleResolved(ctx, base, resolvedItems())
	if got := closedPosts(w); len(got) != 1 || got[0].ThreadTS != "null.1" {
		t.Fatalf("an unlabelled resolve closes the NULL-cluster row only: %+v", got)
	}
	var open int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM incidents WHERE thread_ts = 'stg.1' AND resolved_at IS NULL`).Scan(&open); err != nil || open != 1 {
		t.Fatalf("the stg row must stay open: %d %v", open, err)
	}
	w.poster.Reset()
	r.HandleResolved(ctx, stg, resolvedItems())
	if got := closedPosts(w); len(got) != 1 || got[0].ThreadTS != "stg.1" {
		t.Fatalf("cluster=stg closes the stg row: %+v", got)
	}
}
