package app

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// With DB_HOST the migrations run at startup (TS initialize()), every store gets the pool, the recorder
// gets its sink, and /health checks Postgres too.
func TestBuildWithPostgresMigratesAndChecksIt(t *testing.T) {
	fresh := dbtest.NewDB(t)
	cc := fresh.Config().ConnConfig
	srv := fakeMCP(t)
	l := captureLogs(t)
	a := build(t, env(t, srv.URL, map[string]string{"DB_HOST": cc.Host, "DB_PORT": strconv.Itoa(int(cc.Port)),
		"DB_USERNAME": cc.User, "DB_PASSWORD": cc.Password, "DB_NAME": cc.Database}), external(&slackx.Fake{}))

	entries, _ := migrations.FS.ReadDir(".")
	var applied int
	if err := fresh.QueryRow(context.Background(), "SELECT count(*) FROM schema_migrations").Scan(&applied); err != nil || applied != len(entries) {
		t.Errorf("schema_migrations = %d, %v; want all %d files applied", applied, err, len(entries))
	}
	if want := "Incident memory: Postgres " + cc.Host + ":" + strconv.Itoa(int(cc.Port)) + "/" + cc.Database + " sslmode=disable"; !l.has(want) {
		t.Errorf("no %q in the boot log", want)
	}
	if !a.recorder.Enabled() {
		t.Error("the trace recorder has no sink with Postgres and TRACE_ENABLED unset")
	}
	rec := serve(a, http.MethodGet, "/health", "", "")
	if rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true,"mode":"socket","checks":{"mcp":"up","postgres":"up"}}` {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
}
