package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func dbEnv(pool *pgxpool.Pool) map[string]string {
	cc := pool.Config().ConnConfig
	return map[string]string{"DB_HOST": cc.Host, "DB_PORT": strconv.Itoa(int(cc.Port)),
		"DB_USERNAME": cc.User, "DB_PASSWORD": cc.Password, "DB_NAME": cc.Database}
}

// exhaust takes every connection of pool until the test ends or release runs.
func exhaust(t *testing.T, pool *pgxpool.Pool) (release func()) {
	t.Helper()
	var held []*pgxpool.Conn
	for range pool.Config().MaxConns {
		c, err := pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	release = func() {
		for _, c := range held {
			c.Release()
		}
		held = nil
	}
	t.Cleanup(release)
	return release
}

// R21: the dashboard's requests and the agent's own queries never wait for each other's connections.
func TestAPIHasItsOwnPool(t *testing.T) {
	a := build(t, env(t, fakeMCP(t).URL, dbEnv(dbtest.NewDB(t))), external(&slackx.Fake{}))
	junk := func() int {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		hr := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil).WithContext(ctx)
		hr.AddCookie(&http.Cookie{Name: "__Host-nj_session", Value: "junk"})
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, hr)
		return rec.Code
	}

	release := exhaust(t, a.pool)
	if c := junk(); c != http.StatusUnauthorized {
		t.Errorf("API while the agent's pool is exhausted: %d, want 401 from its own pool", c)
	}
	release()

	if a.apiPool == a.pool || a.apiPool.Config().MaxConns != 3 || a.pool.Config().MaxConns != 5 {
		t.Fatalf("pools: same=%v api=%d agent=%d", a.apiPool == a.pool, a.apiPool.Config().MaxConns, a.pool.Config().MaxConns)
	}
	exhaust(t, a.apiPool)
	if rec := serve(a, http.MethodGet, "/health", "", ""); rec.Code != http.StatusOK {
		t.Errorf("health while the API pool is exhausted: %d %s", rec.Code, rec.Body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := a.pruneSessions(ctx, time.Now()); err != nil {
		t.Errorf("session prune waited for the API pool: %v", err)
	}
	if _, err := a.pruneThrottle(ctx, time.Now()); err != nil {
		t.Errorf("throttle prune waited for the API pool: %v", err)
	}
}

func TestBothPoolsAreClosed(t *testing.T) {
	t.Run("by the closers", func(t *testing.T) {
		a := build(t, env(t, fakeMCP(t).URL, dbEnv(dbtest.NewDB(t))), external(&slackx.Fake{}))
		a.closeClients()
		for name, p := range map[string]*pgxpool.Pool{"agent": a.pool, "api": a.apiPool} {
			if err := p.Ping(context.Background()); err == nil {
				t.Errorf("the %s pool is still open", name)
			}
		}
	})
	t.Run("by a Build that fails after opening them", func(t *testing.T) {
		fresh := dbtest.NewDB(t)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cfg := env(t, "http://127.0.0.1:"+closedPort(t)+"/mcp", dbEnv(fresh))
		if _, err := Build(ctx, cfg, external(&slackx.Fake{})); err == nil {
			t.Fatal("Build succeeded without MCP")
		}
		n := -1
		for deadline := time.Now().Add(3 * time.Second); n != 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if err := fresh.QueryRow(context.Background(),
				`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()`).Scan(&n); err != nil {
				t.Fatal(err)
			}
		}
		if n != 0 {
			t.Errorf("%d connections left open by the failed Build", n)
		}
	})
}

// The API's pool is lazy and the first admin is created on the AGENT's pool: after a boot with an admin to create,
// the API's pool has not opened a single connection (a slow Postgres must not keep the agent from starting).
func TestTheAPIPoolIsLazyAndTheFirstAdminUsesTheAgentsPool(t *testing.T) {
	fresh := dbtest.NewDB(t)
	e := dbEnv(fresh)
	e["NIGHTJAR_ADMIN_USERNAME"], e["NIGHTJAR_ADMIN_PASSWORD"] = "first-admin", "an-obvious-fake-password-1"
	a := build(t, env(t, fakeMCP(t).URL, e), external(&slackx.Fake{}))
	var n int
	if err := fresh.QueryRow(context.Background(), `SELECT count(*) FROM users WHERE username = 'first-admin'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the first admin: %d %v", n, err)
	}
	if c := a.apiPool.Stat().TotalConns(); c != 0 {
		t.Errorf("the API pool holds %d connections after the boot", c)
	}
}
