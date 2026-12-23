package db

import (
	"context"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

func TestPoolConfigIgnoresPGEnv(t *testing.T) {
	t.Setenv("PGHOST", "evil.example,other.example")
	t.Setenv("PGPORT", "6543,6544")
	t.Setenv("PGSSLMODE", "prefer")
	t.Setenv("PGUSER", "envuser")
	pc, err := poolConfig(Config{Host: "db", User: "u", Password: "p", Name: "n", SSLMode: "verify-full"})
	if err != nil {
		t.Fatal(err)
	}
	cc := pc.ConnConfig
	if cc.Host != "db" || cc.Port != 5432 || cc.User != "u" || cc.Database != "n" {
		t.Fatalf("env leaked into config: %+v", cc.Config)
	}
	if len(cc.Fallbacks) != 0 {
		t.Fatalf("fallbacks (plaintext retry targets) survived: %+v", cc.Fallbacks)
	}
	if cc.TLSConfig == nil {
		t.Fatal("verify-full lost its TLS config")
	}
	if pc.MaxConns != 5 {
		t.Fatalf("MaxConns = %d, want 5", pc.MaxConns)
	}
}

func TestPoolConfigRejectsBadPort(t *testing.T) {
	for _, p := range []int{-1, 70000, 65536} {
		if _, err := poolConfig(Config{Host: "db", Port: p}); err == nil {
			t.Fatalf("port %d accepted", p)
		}
	}
}

func TestNewPoolAppliesStatementTimeoutAndMax(t *testing.T) {
	pcfg := dbtest.NewDB(t).Config().ConnConfig
	ctx := context.Background()
	pool, err := NewPool(ctx, Config{Host: pcfg.Host, Port: int(pcfg.Port), User: pcfg.User, Password: pcfg.Password,
		Name: pcfg.Database, ConnectTimeout: 5 * time.Second, StatementTimeout: 7 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var got string
	if err := pool.QueryRow(ctx, "SHOW statement_timeout").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "7s" {
		t.Fatalf("statement_timeout = %q, want 7s", got)
	}
	if n := pool.Config().MaxConns; n != 5 {
		t.Fatalf("MaxConns = %d, want 5", n)
	}
}

func TestNewLazyPoolDoesNotConnectAtOpen(t *testing.T) {
	start := time.Now()
	pool, err := NewLazyPool(context.Background(), Config{Host: "127.0.0.1", Port: 1, User: "u", Name: "d", ConnectTimeout: 5 * time.Second})
	if err != nil || time.Since(start) > time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	pool.Close()
}
