package db

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/migrations"
)

// newDB makes an empty database beside NIGHTJAR_TEST_DATABASE_URL's and returns a pool on it.
// Skips when the URL is unset; never touches anything but the throwaway database it creates.
func newDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("NIGHTJAR_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIGHTJAR_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("nj_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	pc, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	pc.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close(ctx)
	})
	return pool
}

// schemaDump lists every column, index and constraint: the Go-migrated schema is compared with
// a reference built by applying the same files with plain pgx, file by file.
func schemaDump(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	q := `SELECT 'col '||table_name||'.'||column_name||' '||data_type||' '||is_nullable||' '||coalesce(column_default,'') FROM information_schema.columns WHERE table_schema='public' AND table_name<>'schema_migrations'
UNION ALL SELECT 'idx '||indexdef FROM pg_indexes WHERE schemaname='public' AND tablename<>'schema_migrations'
UNION ALL SELECT 'con '||conrelid::regclass||' '||pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace='public'::regnamespace AND conrelid::regclass::text<>'schema_migrations'
ORDER BY 1`
	rows, err := pool.Query(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func appliedCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigrateFromEmpty(t *testing.T) {
	ctx := context.Background()
	got, ref := newDB(t), newDB(t)
	if err := Migrate(ctx, got, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if n := appliedCount(t, got); n != 27 {
		t.Fatalf("applied %d, want 27", n)
	}
	files, _ := migrations.FS.ReadDir(".")
	for _, f := range files {
		b, _ := migrations.FS.ReadFile(f.Name())
		if _, err := ref.Exec(ctx, string(b), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("reference %s: %v", f.Name(), err)
		}
	}
	a, b := schemaDump(t, got), schemaDump(t, ref)
	if len(a) < 100 || fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatalf("schema differs from the reference (%d vs %d entries)", len(a), len(b))
	}
	if err := Migrate(ctx, got, migrations.FS); err != nil { // idempotent
		t.Fatal(err)
	}
}

func TestRecognisesTSAppliedRows(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	// Exactly what the TS runner leaves behind: its DDL for the table and a row per file, no schema.
	if _, err := pool.Exec(ctx, "CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())"); err != nil {
		t.Fatal(err)
	}
	files, _ := migrations.FS.ReadDir(".")
	for _, f := range files {
		if _, err := pool.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", f.Name()); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('public.incidents') IS NOT NULL").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists || appliedCount(t, pool) != 27 {
		t.Fatal("a migration the TS runner recorded was applied again")
	}
}

func TestTwoRunnersApplyOnce(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = Migrate(ctx, pool, migrations.FS) }()
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	var n, distinct int
	if err := pool.QueryRow(ctx, "SELECT count(*), count(DISTINCT version) FROM schema_migrations").Scan(&n, &distinct); err != nil {
		t.Fatal(err)
	}
	if n != 27 || distinct != 27 {
		t.Fatalf("rows %d distinct %d, want 27", n, distinct)
	}
}
