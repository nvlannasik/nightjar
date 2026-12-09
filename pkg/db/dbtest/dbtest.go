// Package dbtest gives DB tests a throwaway database beside NIGHTJAR_TEST_DATABASE_URL's.
package dbtest

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NewDB creates an empty database and returns a pool on it (migrating is the caller's job); both
// are cleaned up with the test. With the URL unset it skips locally but FAILS when CI is set, so a
// misconfigured pipeline cannot pass with its DB tests silently skipped.
func NewDB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("NIGHTJAR_TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("NIGHTJAR_TEST_DATABASE_URL not set in CI: DB tests must run, not skip")
		}
		t.Skip("NIGHTJAR_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(ctx) }) // registered first: runs after the DROP below
	name := fmt.Sprintf("nj_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)") })
	pc, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	pc.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
