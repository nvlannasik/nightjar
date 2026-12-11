package remediation

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

const (
	leaseSeconds = 180 // how long a claimed check is invisible to other pods
	// MaxAttempts: after this many claims a check is abandoned as inconclusive.
	MaxAttempts = 3
	// ClaimBatch is the TS default batch of one poll.
	ClaimBatch = 5
	// AwaitPoll is how often an `awaiting` GitOps check looks at the live object.
	AwaitPoll = 60 * time.Second
	// AwaitApply is how long an awaiting check waits for the merge before it gives up.
	AwaitApply = 24 * time.Hour
)

// Check is one durable "did that fix it?" (migrations/006, 016, 017). Empty Alertname/Namespace/Cluster
// are NULL: a mention-driven remediation has no alert, and a NULL cluster is the local one.
type Check struct {
	ID, RemediationID int64
	Channel, ThreadTS string
	Alertname         string
	Namespace         string
	Target            Target
	Before            *gitops.PodHealth
	Attempts          int
	CreatedAt         time.Time // when the remediation ran: the verdict quotes the REAL wait
	Status            string    // awaiting = a GitOps PR whose change is not running yet; else pending/running
	Expect            *ApplyExpectation
	ApplyBy           *time.Time
	Cluster           string
}

// MaxAttemptsReached: a check claimed more than MaxAttempts times is out of tries.
func MaxAttemptsReached(c Check) bool { return c.Attempts > MaxAttempts }

// CheckStore is the durable schedule and claim. With no pool it is inert, and no failure ever
// propagates: a lost verdict must not break the poller.
type CheckStore struct{ pool *pgxpool.Pool }

// NewCheckStore wraps pool, which may be nil.
func NewCheckStore(pool *pgxpool.Pool) *CheckStore { return &CheckStore{pool: pool} }

// Enabled is whether verification can be stored at all.
func (s *CheckStore) Enabled() bool { return s.pool != nil }

func secs(d time.Duration) int { return int(d / time.Second) }

func jsonOrNil(v any) any {
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// Schedule inserts the check of a remediation; alertname/namespace come from its incident row, which a
// mention-driven remediation has none of (the "none" alert state, stored as NULL). False when one is
// already scheduled (one_check_per_remediation) or on any failure.
func (s *CheckStore) Schedule(ctx context.Context, remediationID int64, channel, threadTS string, target Target, before *gitops.PodHealth, delay time.Duration) bool {
	if s.pool == nil {
		return false
	}
	var b any
	if before != nil {
		b = jsonOrNil(before)
	}
	return s.insert(ctx, remediationID, `INSERT INTO remediation_checks
           (remediation_id, incident_id, channel, thread_ts, alertname, namespace, target, before_state, due_at, cluster)
         SELECT r.id, r.incident_id, $2, $3, i.alertname, i.namespace, $4::jsonb, $5::jsonb,
                now() + ($6::int * interval '1 second'), r.cluster
           FROM remediations r LEFT JOIN incidents i ON i.id = r.incident_id
          WHERE r.id = $1
         ON CONFLICT (remediation_id) DO NOTHING
         RETURNING id`, []any{remediationID, channel, threadTS, jsonOrNil(target), b, secs(delay)}, "scheduling verification")
}

// ScheduleAwaiting is a GitOps PR's check (migrations/016): `awaiting` until the workload runs what the
// PR set, polled every `poll`, and given up after `wait`. No baseline yet: the "before" of a change that
// has not landed is taken when it lands (MarkApplied), or "worse" would compare against a pod that
// predates the fault the PR is for.
func (s *CheckStore) ScheduleAwaiting(ctx context.Context, remediationID int64, channel, threadTS string, target Target, expect ApplyExpectation, poll, wait time.Duration) bool {
	if s.pool == nil {
		return false
	}
	return s.insert(ctx, remediationID, `INSERT INTO remediation_checks
           (remediation_id, incident_id, channel, thread_ts, alertname, namespace, target, status, expect, due_at, apply_by, cluster)
         SELECT r.id, r.incident_id, $2, $3, i.alertname, i.namespace, $4::jsonb, 'awaiting', $5::jsonb,
                now() + ($6::int * interval '1 second'), now() + ($7::int * interval '1 second'), r.cluster
           FROM remediations r LEFT JOIN incidents i ON i.id = r.incident_id
          WHERE r.id = $1
         ON CONFLICT (remediation_id) DO NOTHING
         RETURNING id`, []any{remediationID, channel, threadTS, jsonOrNil(target), jsonOrNil(expect), secs(poll), secs(wait)}, "scheduling the GitOps apply-watch")
}

func (s *CheckStore) insert(ctx context.Context, remediationID int64, sql string, args []any, what string) bool {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		slog.Error("[remediation] "+what+" failed", "remediation", remediationID, "error", err)
		return false
	}
	defer rows.Close()
	inserted := rows.Next()
	if err := rows.Err(); err != nil {
		slog.Error("[remediation] "+what+" failed", "remediation", remediationID, "error", err)
		return false
	}
	return inserted
}

// MarkApplied: the PR's change is running; take the baseline now and start the ordinary verification.
func (s *CheckStore) MarkApplied(ctx context.Context, id int64, before *gitops.PodHealth, delay time.Duration) {
	var b any
	if before != nil {
		b = jsonOrNil(before)
	}
	s.exec(ctx, `UPDATE remediation_checks SET status = 'pending', attempts = 0, before_state = $2::jsonb,
              due_at = now() + ($3::int * interval '1 second')
        WHERE id = $1 AND status = 'awaiting'`, id, b, secs(delay))
}

// WaitMore: not applied yet, look again after d (AwaitPoll). It spends no attempt.
func (s *CheckStore) WaitMore(ctx context.Context, id int64, d time.Duration) {
	s.exec(ctx, `UPDATE remediation_checks SET due_at = now() + ($2::int * interval '1 second') WHERE id = $1 AND status = 'awaiting'`, id, secs(d))
}

// Expire: never applied. Closed with NO verdict, so recall never reads an unmerged PR as a fix that failed.
func (s *CheckStore) Expire(ctx context.Context, id int64, detail string) {
	s.exec(ctx, `UPDATE remediation_checks SET status = 'expired', detail = $2, checked_at = now() WHERE id = $1`, id, jsstr.Cut16(detail, 2000))
}

// Complete records the verdict of a finished check.
func (s *CheckStore) Complete(ctx context.Context, id int64, v Verdict, detail string) {
	s.finish(ctx, id, "done", v, detail)
}

// Abandon: out of attempts. Still a verdict row, so recall sees "we tried and couldn't tell".
func (s *CheckStore) Abandon(ctx context.Context, id int64, detail string) {
	s.finish(ctx, id, "abandoned", Inconclusive, detail)
}

func (s *CheckStore) finish(ctx context.Context, id int64, status string, v Verdict, detail string) {
	s.exec(ctx, `UPDATE remediation_checks SET status = $2, verdict = $3, detail = $4, checked_at = now() WHERE id = $1`,
		id, status, string(v), jsstr.Cut16(detail, 2000))
}

func (s *CheckStore) exec(ctx context.Context, sql string, args ...any) {
	if s.pool == nil {
		return
	}
	if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
		slog.Error("[remediation] updating a check failed", "error", err)
	}
}

// ClaimDue claims what is due, for this pod only, in ONE statement: FOR UPDATE SKIP LOCKED makes
// concurrent pollers take disjoint rows, and pushing due_at forward is the lease, so a pod that dies
// mid-check hands the row back after the lease instead of stranding it in 'running'. An awaiting
// check keeps its status and its attempts.
func (s *CheckStore) ClaimDue(ctx context.Context, limit int) []Check {
	if s.pool == nil {
		return nil
	}
	rows, err := s.pool.Query(ctx, `UPDATE remediation_checks c
            SET status = CASE WHEN c.status = 'awaiting' THEN 'awaiting' ELSE 'running' END,
                attempts = CASE WHEN c.status = 'awaiting' THEN c.attempts ELSE c.attempts + 1 END,
                due_at = now() + ($2::int * interval '1 second')
          WHERE c.id IN (
            SELECT id FROM remediation_checks
             WHERE status IN ('pending', 'running', 'awaiting') AND due_at <= now()
             ORDER BY due_at
             LIMIT $1
             FOR UPDATE SKIP LOCKED)
        RETURNING c.id, c.remediation_id, c.channel, c.thread_ts, c.alertname, c.namespace,
                  c.target, c.before_state, c.attempts, c.created_at, c.status, c.expect, c.apply_by, c.cluster`,
		limit, leaseSeconds)
	if err != nil {
		slog.Error("[remediation] claiming due verifications failed", "error", err)
		return nil
	}
	defer rows.Close()
	var out []Check
	for rows.Next() {
		c, err := scanCheck(rows.Scan)
		if err != nil {
			slog.Error("[remediation] reading a due verification failed", "error", err)
			return out
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		slog.Error("[remediation] claiming due verifications failed", "error", err)
	}
	return out
}

func scanCheck(scan func(...any) error) (Check, error) {
	var (
		c                      Check
		alertname, ns, cluster *string
		target, before, expect []byte
		attempts               int32
	)
	if err := scan(&c.ID, &c.RemediationID, &c.Channel, &c.ThreadTS, &alertname, &ns, &target, &before,
		&attempts, &c.CreatedAt, &c.Status, &expect, &c.ApplyBy, &cluster); err != nil {
		return c, err
	}
	c.Attempts = int(attempts)
	c.Alertname, c.Namespace, c.Cluster = deref(alertname), deref(ns), deref(cluster)
	if err := json.Unmarshal(target, &c.Target); err != nil {
		return c, err
	}
	if before != nil {
		_ = json.Unmarshal(before, &c.Before) // a JSON null stays nil
	}
	if expect != nil {
		_ = json.Unmarshal(expect, &c.Expect)
	}
	return c, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
