package incidents

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nvlannasik/nightjar/pkg/db"
)

// The dashboard's alert memory (TS queries.ts memoryKeys, memoryKey, threadIncidents): what the agent recalls
// is keyed by alertname + namespace, and a NULL namespace is a key of its own.

// keyDetailLimit is how many rows of each tier a key's page shows.
const keyDetailLimit = 20

// KeyFilter narrows the keys; nil does not filter. Page is 1-based.
type KeyFilter struct {
	Alertname, Namespace *string
	Page                 int
}

// KeyRow is one remembered key. Remediations counts only those that ran (succeeded or failed), the rows
// remediation recall reads.
type KeyRow struct {
	Alertname                                     string
	Namespace                                     *string
	RCAs, Learned, Remediations, Recovered, Worse int
	LastSeen                                      time.Time
}

// KeyPage is one page of keys. Total counts the keys, also for a page past the end, and stops at CountCap.
type KeyPage struct {
	Rows    []KeyRow
	Total   int
	HasMore bool
}

// keysCTE is the keys of top-level incidents only: a child of a correlated incident is not memory of its own.
const keysCTE = `SELECT alertname, namespace, count(*)::int AS rcas, max(created_at) AS last_seen
                   FROM incidents
                  WHERE ` + topLevel + `
                    AND ($1::text IS NULL OR alertname = $1)
                    AND ($2::text IS NULL OR namespace = $2)
                  GROUP BY alertname, namespace`

const (
	sameKey = `i.alertname = k.alertname AND i.namespace IS NOT DISTINCT FROM k.namespace`
	ran     = `FROM remediations r JOIN incidents i ON i.id = r.incident_id`
)

// MemoryKeys answers one page of keys, learned first then last seen. The page and the count share one snapshot.
// The count stops at CountCap keys: a deployment with more distinct alert keys than that is not this one.
func (s *Store) MemoryKeys(ctx context.Context, f KeyFilter) (KeyPage, error) {
	out := KeyPage{Rows: []KeyRow{}}
	if s.pool == nil {
		return out, nil
	}
	offset := (max(f.Page, 1) - 1) * PageSize
	b := &pgx.Batch{}
	b.Queue(`WITH keys AS (`+keysCTE+`)
	  SELECT k.alertname, k.namespace, k.rcas, k.last_seen,
	         (SELECT count(*)::int FROM incident_feedback f JOIN incidents i ON i.id = f.incident_id WHERE `+sameKey+`) AS learned,
	         (SELECT count(*)::int `+ran+` WHERE `+sameKey+` AND r.status IN ('succeeded', 'failed')) AS remediations,
	         (SELECT count(*)::int `+ran+` JOIN remediation_checks c ON c.remediation_id = r.id
	           WHERE `+sameKey+` AND c.verdict = 'recovered') AS recovered,
	         (SELECT count(*)::int `+ran+` JOIN remediation_checks c ON c.remediation_id = r.id
	           WHERE `+sameKey+` AND c.verdict = 'worse') AS worse
	    FROM keys k
	   ORDER BY learned DESC, k.last_seen DESC, k.alertname, k.namespace
	   LIMIT $3 OFFSET $4`, f.Alertname, f.Namespace, PageSize+1, offset)
	b.Queue(`SELECT count(*)::int FROM (SELECT 1 FROM (`+keysCTE+`) k LIMIT $3) c`, f.Alertname, f.Namespace, CountCap)
	err := db.ReadOnly(ctx, s.pool, b, func(br pgx.BatchResults) error {
		if err := scanAll(br, &out.Rows, func(r *KeyRow) []any {
			return []any{&r.Alertname, &r.Namespace, &r.RCAs, &r.LastSeen, &r.Learned, &r.Remediations, &r.Recovered, &r.Worse}
		}); err != nil {
			return err
		}
		return br.QueryRow().Scan(&out.Total)
	})
	if err != nil {
		return KeyPage{}, err
	}
	if out.HasMore = len(out.Rows) > PageSize; out.HasMore {
		out.Rows = out.Rows[:PageSize]
	}
	return out, nil
}

// LearnedRow is what on-call confirmed about an incident of the key.
type LearnedRow struct {
	IncidentID                                 int64
	SlackUser, ConfirmedRootCause, ActionTaken *string
	Outcome                                    *string
	CreatedAt                                  time.Time
}

// RCARow is the agent's own stored RCA of an incident of the key.
type RCARow struct {
	IncidentID                      int64
	CreatedAt                       time.Time
	Severity, Confidence, RootCause *string
}

// KeyRemediation is an executed remediation of the key; Verdict is nil until it was checked.
type KeyRemediation struct {
	IncidentID int64
	Summary    string
	Status     string
	Verdict    *string
	CreatedAt  time.Time
}

// KeyDetail is one key's sources, tier by tier: the rows behind what recall prints for it.
type KeyDetail struct {
	Learned      []LearnedRow
	RCAs         []RCARow
	Remediations []KeyRemediation
}

// MemoryKey reads the three tiers of one key in one snapshot; namespace nil is the NULL-namespace key.
func (s *Store) MemoryKey(ctx context.Context, alertname string, namespace *string) (KeyDetail, error) {
	out := KeyDetail{Learned: []LearnedRow{}, RCAs: []RCARow{}, Remediations: []KeyRemediation{}}
	if s.pool == nil {
		return out, nil
	}
	const key = `i.alertname = $1 AND i.namespace IS NOT DISTINCT FROM $2`
	b := &pgx.Batch{}
	b.Queue(`SELECT f.incident_id, f.slack_user, f.confirmed_root_cause, f.action_taken, f.outcome, f.created_at
	           FROM incident_feedback f JOIN incidents i ON i.id = f.incident_id
	          WHERE `+key+` ORDER BY f.created_at DESC, f.id DESC LIMIT $3`, alertname, namespace, keyDetailLimit)
	b.Queue(`SELECT i.id, i.created_at, i.severity, i.confidence, i.root_cause FROM incidents i
	          WHERE `+key+` AND `+topLevel+` ORDER BY i.created_at DESC, i.id DESC LIMIT $3`, alertname, namespace, keyDetailLimit)
	b.Queue(`SELECT r.incident_id, COALESCE(r.params->>'summary', '(remediation)'), r.status, c.verdict, r.created_at
	           FROM remediations r JOIN incidents i ON i.id = r.incident_id
	           LEFT JOIN remediation_checks c ON c.remediation_id = r.id
	          WHERE `+key+` AND r.status IN ('succeeded', 'failed') ORDER BY r.created_at DESC, r.id DESC LIMIT $3`, alertname, namespace, keyDetailLimit)
	err := db.ReadOnly(ctx, s.pool, b, func(br pgx.BatchResults) error {
		if err := scanAll(br, &out.Learned, func(r *LearnedRow) []any {
			return []any{&r.IncidentID, &r.SlackUser, &r.ConfirmedRootCause, &r.ActionTaken, &r.Outcome, &r.CreatedAt}
		}); err != nil {
			return err
		}
		if err := scanAll(br, &out.RCAs, func(r *RCARow) []any {
			return []any{&r.IncidentID, &r.CreatedAt, &r.Severity, &r.Confidence, &r.RootCause}
		}); err != nil {
			return err
		}
		return scanAll(br, &out.Remediations, func(r *KeyRemediation) []any {
			return []any{&r.IncidentID, &r.Summary, &r.Status, &r.Verdict, &r.CreatedAt}
		})
	})
	if err != nil {
		return KeyDetail{}, err
	}
	return out, nil
}

// scanAll reads the batch's next result into dst, one row per element.
func scanAll[T any](br pgx.BatchResults, dst *[]T, dest func(*T) []any) error {
	rows, err := br.Query()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r T
		if err := rows.Scan(dest(&r)...); err != nil {
			return err
		}
		*dst = append(*dst, r)
	}
	return rows.Err()
}

// ThreadIncident is the incident a thread was opened for: what the thread is about, which its timestamp is not.
type ThreadIncident struct {
	ID        int64
	Alertname string
	Headline  *string // as the incidents list says it
	Severity  *string
	Resolved  bool
}

// ThreadIncidents maps each thread to the first top-level incident opened in it; a thread with none is absent.
func (s *Store) ThreadIncidents(ctx context.Context, threads []string) (map[string]ThreadIncident, error) {
	out := map[string]ThreadIncident{}
	if s.pool == nil || len(threads) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT ON (thread_ts) thread_ts, incidents.id, alertname, `+HeadlineCol+`, severity, resolved_at IS NOT NULL
		   FROM incidents `+causeJoin+` WHERE thread_ts = ANY($1) AND `+topLevel+`
		  ORDER BY thread_ts, created_at, incidents.id LIMIT $2`, threads, len(threads))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ts string
		var t ThreadIncident
		if err := rows.Scan(&ts, &t.ID, &t.Alertname, &t.Headline, &t.Severity, &t.Resolved); err != nil {
			return nil, err
		}
		out[ts] = t
	}
	return out, rows.Err()
}

// ThreadChannel is the Slack channel a thread was posted in, from any row of it (a merged alert's too, which
// topLevel leaves out), a top-level one first. "" when no row of the thread says one.
func (s *Store) ThreadChannel(ctx context.Context, thread string) (string, error) {
	if s.pool == nil {
		return "", nil
	}
	var ch string
	err := s.pool.QueryRow(ctx,
		`SELECT channel FROM incidents WHERE thread_ts = $1 AND channel IS NOT NULL AND channel <> ''
		  ORDER BY (`+topLevel+`) DESC, created_at, id LIMIT 1`, thread).Scan(&ch)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return ch, err
}
