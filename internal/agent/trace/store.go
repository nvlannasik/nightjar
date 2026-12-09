package trace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Row is one agent_events row (created_at is the database's now()).
type Row struct {
	ThreadTs string
	Seq      int
	Kind     string // start | llm | tool | gate | end
	Name     *string
	Outcome  *string
	Payload  map[string]any
}

// Store limits, as TS.
const (
	// InsertChunk is rows per INSERT: six parameters each stays far under Postgres' 65535 limit.
	InsertChunk       = 500
	RunRetentionDays  = 30
	GateRetentionDays = 180
	// pruneLimit is rows deleted per kind per pass: a backlog is worked off over passes.
	pruneLimit = 5000
	pruneEvery = time.Hour
)

// Store writes agent_events. A nil pool makes every method a no-op: a lost trace never fails the
// investigation it describes.
type Store struct {
	pool      *pgxpool.Pool
	mu        sync.Mutex
	lastPrune time.Time
}

// NewStore wraps pool (nil allowed).
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Insert writes rows in chunks of InsertChunk. A failed chunk does not stop the next ones; the
// joined error is for the caller to log.
func (s *Store) Insert(ctx context.Context, rows []Row) error {
	if s.pool == nil {
		return nil
	}
	var errs []error
	for i := 0; i < len(rows); i += InsertChunk {
		chunk := rows[i:min(i+InsertChunk, len(rows))]
		if err := s.insertChunk(ctx, chunk); err != nil {
			errs = append(errs, fmt.Errorf("insert of %d event(s) for %s: %w", len(chunk), chunk[0].ThreadTs, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Store) insertChunk(ctx context.Context, chunk []Row) error {
	args := make([]any, 0, len(chunk)*6)
	sql := "INSERT INTO agent_events (thread_ts, seq, kind, name, outcome, payload) VALUES "
	for j, r := range chunk {
		b, err := json.Marshal(r.Payload)
		if err != nil {
			return err
		}
		args = append(args, r.ThreadTs, r.Seq, r.Kind, r.Name, r.Outcome, string(b))
		if j > 0 {
			sql += ", "
		}
		n := j * 6
		sql += fmt.Sprintf("($%d, $%d, $%d, $%d, $%d, $%d::jsonb)", n+1, n+2, n+3, n+4, n+5, n+6)
	}
	_, err := s.pool.Exec(ctx, sql, args...)
	return err
}

// Prune applies retention (run bodies 30 days, gate rows 180) at most once an hour, and returns the
// rows deleted; 0 on any failure.
func (s *Store) Prune(ctx context.Context) int {
	if s.pool == nil {
		return 0
	}
	s.mu.Lock()
	if time.Since(s.lastPrune) < pruneEvery {
		s.mu.Unlock()
		return 0
	}
	s.lastPrune = time.Now()
	s.mu.Unlock()
	total := 0
	for _, q := range []struct {
		where string
		days  int
	}{{"kind <> 'gate'", RunRetentionDays}, {"kind = 'gate'", GateRetentionDays}} {
		tag, err := s.pool.Exec(ctx, fmt.Sprintf(
			`DELETE FROM agent_events WHERE id IN (SELECT id FROM agent_events
			   WHERE %s AND created_at < now() - make_interval(days => $1) LIMIT %d)`, q.where, pruneLimit), q.days)
		if err != nil {
			logger.FromContext(ctx).Warn("trace: prune failed", "err", err)
			return total
		}
		total += int(tag.RowsAffected())
	}
	return total
}
