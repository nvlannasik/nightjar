// Package usage stores one llm_usage row per LLM call. Best effort: losing a cost data point
// must never fail the investigation that produced it, so nothing here returns an error.
package usage

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Row is one call. Empty strings are stored as NULL (the non-router providers have no backend/route).
type Row struct {
	ThreadTs, Backend, Route, Model string
	Usage                           wire.TokenUsage
}

// Store writes to llm_usage; a nil pool, or a nil *Store behind a UsageRecorder interface, makes every
// method a silent no-op.
type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// writeTimeout bounds a write: pgxpool has no acquire timeout, so a stuck Postgres would otherwise
// hold the caller forever. A var so the test can shorten it.
var writeTimeout = 5 * time.Second

// detached: the write outlives a cancelled investigation (TS ignored cancellation here) but not a hung DB.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
}

// Record inserts the row; a failure is logged and swallowed. TS fires and forgets, so the agent loop
// calls it with `go` once per LLM round; it stays synchronous here (bounded by writeTimeout).
func (s *Store) Record(ctx context.Context, r Row) {
	if s == nil || s.pool == nil {
		return
	}
	wctx, cancel := detached(ctx)
	defer cancel()
	_, err := s.pool.Exec(wctx,
		`INSERT INTO llm_usage
           (thread_ts, backend, route, model, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		nullable(r.ThreadTs), nullable(r.Backend), nullable(r.Route), nullable(r.Model),
		r.Usage.InputTokens, r.Usage.OutputTokens, r.Usage.CacheReadTokens, r.Usage.CacheCreationTokens)
	if err != nil {
		logger.FromContext(ctx).Warn("usage: insert failed (cost data point lost, investigation unaffected)", "err", err)
	}
}

// LinkToIncident claims the thread's unlinked rows once the incident row exists. `incident_id IS NULL`
// keeps a second incident in the same thread from taking the first one's rows; the LIKE arm claims the
// sub-agents' rows (`<threadTs>/sub-N`), which spent tokens on the parent's incident.
func (s *Store) LinkToIncident(ctx context.Context, incidentID int64, threadTs string) {
	if s == nil || s.pool == nil {
		return
	}
	wctx, cancel := detached(ctx)
	defer cancel()
	_, err := s.pool.Exec(wctx,
		`UPDATE llm_usage SET incident_id = $1
           WHERE (thread_ts = $2 OR thread_ts LIKE $2 || '/sub-%') AND incident_id IS NULL`,
		incidentID, threadTs)
	if err != nil {
		logger.FromContext(ctx).Warn(fmt.Sprintf("usage: backfill failed for incident %d", incidentID), "err", err)
	}
}
