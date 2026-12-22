package api

import (
	"context"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

// D4 end to end: a deleted object's manifest reaches a read_only reader through neither column.
func TestGetIncidentNeverShowsABackupManifest(t *testing.T) {
	pool := dbtest.NewDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	var inc int64
	if err := pool.QueryRow(ctx, `INSERT INTO incidents (alertname, rca) VALUES ('A', '') RETURNING id`).Scan(&inc); err != nil {
		t.Fatal(err)
	}
	const secret = "hunter2-invented-config-value"
	stored := `{"action":"delete_orphan","backupManifest":{"data":{"password":"` + secret + `"},"kind":"ConfigMap"},"restoreWith":"kubectl apply"`
	for i, c := range []struct{ params, result string }{
		{`{"backupManifest":{"data":{"password":"` + secret + `"}}}`, stored},
		{`{"target":"x"}`, stored},
		{`{"backupManifest":{"data":{"password":"` + secret + `"}}}`, "deleted"},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO remediations (incident_id, action, params, status, result, created_at)
			VALUES ($1, 'k8s_delete_orphan', $2::jsonb, 'succeeded', $3, now() + $4 * interval '1 second')`, inc, c.params, c.result, i); err != nil {
			t.Fatal(err)
		}
	}
	fx := newIncRig(t, func(d *Deps) { d.Remediations = remediation.NewStore(pool) })
	fx.inc.detail.ID = inc
	code, body := fx.get("/incidents/7")
	if code != 200 || strings.Contains(body, secret) || strings.Count(body, `"has_backup":true`) != 3 {
		t.Fatalf("%d %s", code, body)
	}
}
