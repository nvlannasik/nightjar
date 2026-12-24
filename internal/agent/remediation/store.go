// Package remediation is the guarded-remediation data layer (migrations 002, 006, 009, 010, 016, 017):
// the proposals and their cards, the post-remediation checks, the pure rules that turn a re-read into
// a verdict, and the "Previously remediated" recall. The tables are shared with the TypeScript agent
// during a rollback, so every statement keeps the TS shape, a NULL cluster reads as the local one, and
// every claim is ONE statement: two pods, or a double click, never both act.
package remediation

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Store is the remediations table. The row doubles as the idempotency lock: status flips are atomic
// UPDATE ... WHERE status = ..., so exactly one caller wins. With no pool every read is empty and every
// write a no-op.
type Store struct{ pool *pgxpool.Pool }

// NewStore wraps pool, which may be nil.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// ProposeResult is how Propose ended.
type ProposeResult int

// The Propose outcomes. Failed also covers no database.
const (
	ProposeFailed ProposeResult = iota
	ProposeStored
	ProposeDuplicate
)

// Propose inserts a proposed remediation. The partial unique index (one active remediation per
// incident) makes a duplicate card impossible across pods; 23505 reports it cleanly. incidentID is nil
// for a mention-driven investigation (NULLs are distinct in that index, so the guard applies to
// alert-driven remediations only). cluster "" is NULL: the local one.
func (s *Store) Propose(ctx context.Context, incidentID *int64, action string, params map[string]any, cluster string) (int64, ProposeResult) {
	if s.pool == nil {
		return 0, ProposeFailed
	}
	var cl any
	if cluster != "" {
		cl = cluster
	}
	var id int64
	err := s.pool.QueryRow(ctx,
		`INSERT INTO remediations (incident_id, action, params, status, proposed_by, cluster)
         VALUES ($1, $2, $3, 'proposed', 'agent', $4)
         RETURNING id`, incidentID, action, params, cl).Scan(&id)
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return id, ProposeStored
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		return 0, ProposeDuplicate
	}
	slog.Error("[remediation] propose failed", "error", err)
	return 0, ProposeFailed
}

// PendingFor is a card already waiting for a human, for this exact action and target, in ANY incident
// (one_active_remediation is unique per incident only). Matched on params.target, which all store sites
// write, so a GitOps PR card and a direct-patch card for the same workload collide.
//
// WITHIN THE APPROVAL WINDOW: that clause is the difference between a guard and a deadlock. A card
// nobody touched stays `proposed` for ever, and unbounded this query would let stale cards block every
// future proposal for their workload, silently.
func (s *Store) PendingFor(ctx context.Context, target string) (int64, bool, error) {
	if s.pool == nil {
		return 0, false, nil
	}
	var id int64
	err := s.pool.QueryRow(ctx,
		`SELECT id FROM remediations
        WHERE status = 'proposed'
          AND params->>'target' = $1
          AND created_at > now() - interval '`+expiry+`'
        ORDER BY id DESC LIMIT 1`, target).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// expiry is the approval window; the incident list reads the same constant to say who is waited for.
const expiry = incidents.ApprovalWindow

// ClaimKind is how a claim ended.
type ClaimKind int

// The ClaimResult variants (TS: the object, "expired", "taken", null).
const (
	ClaimNone    ClaimKind = iota // no such row (or no database)
	ClaimWon                      // proposed -> executing, by this caller
	ClaimExpired                  // still proposed, but past the window: closed out as rejected
	ClaimTaken                    // someone else already handled it
)

// ClaimResult carries the action to run on ClaimWon. Cluster "" is the local cluster.
type ClaimResult struct {
	Kind    ClaimKind
	Action  string
	Params  map[string]any
	Cluster string
}

// ClaimForExecution is the atomic approve + claim: proposed -> executing in one statement, bounded by
// the approval window. Zero rows updated = someone else handled it, or it expired; a late click on a
// still-proposed row closes it out as rejected.
func (s *Store) ClaimForExecution(ctx context.Context, id int64, approvedBy string) (ClaimResult, error) {
	if s.pool == nil {
		return ClaimResult{}, nil
	}
	var r ClaimResult
	var cluster *string
	err := s.pool.QueryRow(ctx,
		`UPDATE remediations SET status = 'executing', approved_by = $2, executed_at = now()
        WHERE id = $1 AND status = 'proposed' AND created_at > now() - interval '`+expiry+`'
        RETURNING action, params, cluster`, id, approvedBy).Scan(&r.Action, &r.Params, &cluster)
	if err == nil {
		r.Kind, r.Cluster = ClaimWon, deref(cluster)
		return r, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return ClaimResult{}, err
	}
	var status string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM remediations WHERE id = $1`, id).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ClaimResult{}, nil
		}
		return ClaimResult{}, err
	}
	if status != "proposed" {
		return ClaimResult{Kind: ClaimTaken}, nil
	}
	_, err = s.pool.Exec(ctx,
		`UPDATE remediations SET status = 'rejected', result = 'expired (approval window passed)' WHERE id = $1 AND status = 'proposed'`, id)
	return ClaimResult{Kind: ClaimExpired}, err
}

// Decline closes a still-proposed card: ClaimWon flipped it, ClaimTaken it was not proposed any more, ClaimNone
// there is no such row. One UPDATE decides; the read after it only names the refusal, and when that read
// fails the refusal is ClaimTaken (logged), as a click in Slack has always been told.
func (s *Store) Decline(ctx context.Context, id int64, by string) (ClaimKind, error) {
	if s.pool == nil {
		return ClaimNone, nil
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE remediations SET status = 'rejected', approved_by = $2 WHERE id = $1 AND status = 'proposed'`, id, by)
	if err != nil {
		return ClaimNone, err
	}
	if tag.RowsAffected() > 0 {
		return ClaimWon, nil
	}
	var one int
	if err := s.pool.QueryRow(ctx, `SELECT 1 FROM remediations WHERE id = $1`, id).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
		return ClaimNone, nil
	} else if err != nil {
		slog.Error("[remediation] could not name a refused reject", "id", id, "error", err)
	}
	return ClaimTaken, nil
}

// Lapsed is true for a row that closed because its approval window passed: rejected with nobody to have
// rejected it, which only an expiry writes (the sweep, or a late claim). It names a refusal a claim has already
// made and decides nothing; an error means the answer is not known.
func (s *Store) Lapsed(ctx context.Context, id int64) (bool, error) {
	if s.pool == nil {
		return false, nil
	}
	var lapsed bool
	err := s.pool.QueryRow(ctx, `SELECT status = 'rejected' AND approved_by IS NULL FROM remediations WHERE id = $1`, id).Scan(&lapsed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return lapsed, err
}

// Finish records how an executed remediation ended. result is cut to 2000 (UTF-16 units, as TS).
// Best effort: a failure is logged, never propagated.
func (s *Store) Finish(ctx context.Context, id int64, ok bool, result string) {
	if s.pool == nil {
		return
	}
	status := "failed"
	if ok {
		status = "succeeded"
	}
	if _, err := s.pool.Exec(ctx, `UPDATE remediations SET status = $2, result = $3 WHERE id = $1`, id, status, jsstr.Cut16(result, 2000)); err != nil {
		slog.Error("[remediation] finish failed", "id", id, "error", err)
	}
}
