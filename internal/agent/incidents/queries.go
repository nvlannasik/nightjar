package incidents

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The rest of IncidentMemory: lookups by thread or id, feedback, the recurrence candidates and the
// reconciler's reads and claims. Each statement is the TS one.

// FindIncidentByThread is the id of the thread's top-level incident (the parent's, when the thread
// also holds children), 0 when there is none.
func (s *Store) FindIncidentByThread(ctx context.Context, channel, threadTs string) (int64, error) {
	if s.pool == nil {
		return 0, nil
	}
	var id int64
	err := s.pool.QueryRow(ctx,
		`SELECT id FROM incidents WHERE channel = $1 AND thread_ts = $2 AND `+topLevel+` ORDER BY created_at DESC LIMIT 1`,
		channel, threadTs).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// RootCauseOf is what a one-click "the RCA was right" confirms: the stored root cause ("" = none).
// found is false when there is no such incident.
func (s *Store) RootCauseOf(ctx context.Context, id int64) (alertname, rootCause string, found bool, err error) {
	if s.pool == nil {
		return "", "", false, nil
	}
	var rc *string
	err = s.pool.QueryRow(ctx, `SELECT alertname, root_cause FROM incidents WHERE id = $1`, id).Scan(&alertname, &rc)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return alertname, str(rc), err == nil, err
}

// StoreFeedback stores human-confirmed feedback, idempotent per (incident_id, trigger_key) through
// the unique index: a duplicate trigger is FeedbackDuplicate, not an error.
func (s *Store) StoreFeedback(ctx context.Context, incidentID int64, fb Feedback) (FeedbackResult, error) {
	if s.pool == nil {
		return FeedbackFailed, nil
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO incident_feedback
           (incident_id, slack_user, confirmed_root_cause, action_taken, outcome, raw_excerpt, trigger_key)
         VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		incidentID, fb.SlackUser, fb.ConfirmedRootCause, fb.ActionTaken, fb.Outcome, fb.RawExcerpt, fb.TriggerKey)
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return FeedbackStored, nil
	case errors.As(err, &pgErr) && pgErr.Code == "23505": // unique_violation
		return FeedbackDuplicate, nil
	}
	return FeedbackFailed, err
}

// ChangesForThread is the newest change timeline stored for a Slack thread (the rollback gate's
// fallback when this process did not collect it). nil when none.
func (s *Store) ChangesForThread(ctx context.Context, threadTs string) (json.RawMessage, error) {
	if s.pool == nil {
		return nil, nil
	}
	var raw []byte
	err := s.pool.QueryRow(ctx,
		`SELECT changes FROM incidents WHERE thread_ts = $1 AND changes IS NOT NULL AND `+topLevel+` ORDER BY id DESC LIMIT 1`,
		threadTs).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return raw, err
}

// ResolvedRecently is the top-level incidents of alertname resolved in the last `hours` that
// concluded something: the candidates for a recurrence. The caller matches the subject.
//
// Callers pass ScopeFor, not ResolveScope: TS recentRepeat uses alertCluster with NO local fallback,
// so an unlabelled alert matches only unlabelled rows.
func (s *Store) ResolvedRecently(ctx context.Context, alertname string, hours int, scope *Scope) ([]RecentResolved, error) {
	if s.pool == nil {
		return nil, nil
	}
	sql := `SELECT id, created_at, resolved_at, root_cause, group_labels, subjects FROM incidents
          WHERE alertname = $1 AND ` + topLevel + ` AND resolved_at IS NOT NULL AND root_cause IS NOT NULL
            AND group_labels IS NOT NULL AND resolved_at > now() - make_interval(hours => $2)`
	args := []any{alertname, hours}
	if scope != nil {
		sql += `
            AND COALESCE(cluster, $3::text) IS NOT DISTINCT FROM $4::text`
		args = append(args, scope.Local, scope.Cluster)
	}
	rows, err := s.pool.Query(ctx, sql+`
          ORDER BY resolved_at DESC LIMIT 20`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RecentResolved
	for rows.Next() {
		var r RecentResolved
		if err := rows.Scan(&r.ID, &r.CreatedAt, &r.ResolvedAt, &r.RootCause, &r.GroupLabels, &r.Subjects); err != nil {
			return nil, err
		}
		if r.Subjects == nil {
			r.Subjects = []string{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkRepeat marks id as a recurrence of `of` (migrations/024).
func (s *Store) MarkRepeat(ctx context.Context, id, of int64) error {
	if s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE incidents SET repeat_of = $2 WHERE id = $1`, id, of)
	return err
}

// ListUnresolved is the sweeper's candidates, oldest first. minAgeSeconds keeps freshly opened
// incidents out of reach: Alertmanager's view of an alert needs time to settle before absence reads
// as recovery.
func (s *Store) ListUnresolved(ctx context.Context, minAgeSeconds, limit int) ([]UnresolvedIncident, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, alertname, namespace, channel, thread_ts, group_labels, cleared_seen_at, cluster
           FROM incidents
          WHERE resolved_at IS NULL
            AND alertname IS NOT NULL
            AND created_at < now() - ($1::int * interval '1 second')
          ORDER BY created_at
          LIMIT $2`, minAgeSeconds, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UnresolvedIncident
	for rows.Next() {
		var u UnresolvedIncident
		var channel, thread *string
		if err := rows.Scan(&u.ID, &u.Alertname, &u.Namespace, &channel, &thread, &u.GroupLabels, &u.ClearedSeenAt, &u.Cluster); err != nil {
			return nil, err
		}
		u.Channel, u.ThreadTs = str(channel), str(thread)
		out = append(out, u)
	}
	return out, rows.Err()
}

// NoteClearedSeen records the first pass that saw the alert gone. It only ever sets the timestamp:
// overwriting it would restart the confirmation window forever.
func (s *Store) NoteClearedSeen(ctx context.Context, ids []int64) error {
	return s.updateCleared(ctx, ids, `UPDATE incidents SET cleared_seen_at = now() WHERE id = ANY($1::bigint[]) AND cleared_seen_at IS NULL`)
}

// ResetClearedSeen drops the sighting (the alert is back before the window elapsed): it has to be
// seen clear twice again from scratch.
func (s *Store) ResetClearedSeen(ctx context.Context, ids []int64) error {
	return s.updateCleared(ctx, ids, `UPDATE incidents SET cleared_seen_at = NULL WHERE id = ANY($1::bigint[])`)
}

func (s *Store) updateCleared(ctx context.Context, ids []int64, sql string) error {
	if s.pool == nil || len(ids) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, sql, ids)
	return err
}

// MarkResolvedByID closes one incident by id. `resolved_at IS NULL` in the WHERE is the concurrency
// guard: with several replicas sweeping, exactly one UPDATE returns a row, so exactly one pod posts
// the checkmark. nil when it was already resolved (or does not exist).
func (s *Store) MarkResolvedByID(ctx context.Context, id int64, by string) (*ResolvedIncident, error) {
	return s.flip(ctx, `UPDATE incidents SET resolved_at = now(), resolved_by = $2, cleared_seen_at = NULL
          WHERE id = $1 AND resolved_at IS NULL
          RETURNING channel, thread_ts, alertname, namespace, group_labels`, id, by)
}

// ReopenByID is on-call saying it is not over: the same guard in reverse, so a second `reopen` is
// reported as "already firing" (nil) instead of silently doing nothing. The cleared sighting goes
// too: the sweeper must re-earn its two passes.
func (s *Store) ReopenByID(ctx context.Context, id int64, by string) (*ResolvedIncident, error) {
	return s.flip(ctx, `UPDATE incidents SET resolved_at = NULL, resolved_by = $2, cleared_seen_at = NULL
          WHERE id = $1 AND resolved_at IS NOT NULL
          RETURNING channel, thread_ts, alertname, namespace, group_labels`, id, by)
}

func (s *Store) flip(ctx context.Context, sql string, id int64, by string) (*ResolvedIncident, error) {
	if s.pool == nil {
		return nil, nil
	}
	var r ResolvedIncident
	var channel, thread *string
	err := s.pool.QueryRow(ctx, sql, id, by).Scan(&channel, &thread, &r.Alertname, &r.Namespace, &r.GroupLabels)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.Channel, r.ThreadTs = str(channel), str(thread)
	return &r, nil
}
