package db

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lockKey is the TS runner's fixed advisory lock, so Go and TS pods serialise together.
const lockKey = 4927312

// Pending returns the .sql files not yet applied, in lexical order (the TS pendingMigrations).
func Pending(files []string, applied map[string]bool) []string {
	out := []string{}
	for _, f := range files {
		if strings.HasSuffix(f, ".sql") && !applied[f] {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

// Migrate applies pending migrations under the advisory lock; each file runs in its own
// transaction with its schema_migrations row, so a failure leaves no half-applied file.
func Migrate(ctx context.Context, pool *pgxpool.Pool, dir fs.FS) error {
	entries, err := fs.ReadDir(dir, ".")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		files = append(files, e.Name())
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
		return err
	}
	defer func() { // fresh ctx: a cancelled one must still release the lock
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(uctx, "SELECT pg_advisory_unlock($1)", lockKey)
	}()
	return applyAll(ctx, conn.Conn(), dir, files)
}

func applyAll(ctx context.Context, conn *pgx.Conn, dir fs.FS, files []string) error {
	if _, err := conn.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())"); err != nil {
		return err
	}
	rows, err := conn.Query(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return err
	}
	applied := map[string]bool{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return err
		}
		applied[v] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	pending := Pending(files, applied)
	if len(pending) == 0 {
		slog.Info("[migrate] schema up to date")
		return nil
	}
	for _, f := range pending {
		sql, err := fs.ReadFile(dir, f)
		if err != nil {
			return err
		}
		slog.Info("[migrate] applying " + f)
		if err := applyOne(ctx, conn, f, string(sql)); err != nil {
			return fmt.Errorf("Migration %s failed: %w", f, err) //nolint:staticcheck // message kept from the TS runner
		}
	}
	slog.Info(fmt.Sprintf("[migrate] applied %d migration(s)", len(pending)))
	return nil
}

func applyOne(ctx context.Context, conn *pgx.Conn, file, sql string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	// simple protocol: a file is many statements, as the TS client.query(sql) sent it.
	if _, err := tx.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", file); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}
