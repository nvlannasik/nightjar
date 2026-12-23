package incidents

import (
	"context"
	"time"
)

// ReplayCandidate is a recent top-level incident whose recorded run is worth keeping as a regression case, and
// the signals that say so: a human's confirmed root cause (the only one that grades the RCA rather than
// snapshotting it), then the outcomes someone had to correct.
type ReplayCandidate struct {
	IncidentID                    int64
	ThreadTs, Alertname           string
	Namespace                     *string
	CreatedAt                     time.Time
	Confirmed, Rejected, NotFixed bool
	Gates                         []string // of iteration-ceiling, deadline, scope-decline and unsafe-advice, those that fired
}

// replayCandidatesSQL: idx_incidents_thread is not used (the window is by created_at over a small table); the
// two EXISTS on agent_events probe agent_events_thread (thread_ts, seq) and agent_events_gate (kind, name,
// created_at), and the feedback and remediation probes use their incident_id keys. The prod/bench split is not
// made, as in TS: only a run that was recorded counts.
const replayCandidatesSQL = `
SELECT i.id, i.thread_ts, i.alertname, i.namespace, i.created_at,
       EXISTS (SELECT 1 FROM incident_feedback f WHERE f.incident_id = i.id AND f.confirmed_root_cause IS NOT NULL),
       EXISTS (SELECT 1 FROM remediations r WHERE r.incident_id = i.id AND r.status = 'rejected'),
       EXISTS (SELECT 1 FROM remediations r JOIN remediation_checks c ON c.remediation_id = r.id
                WHERE r.incident_id = i.id AND c.verdict IN ('unchanged', 'worse')),
       ARRAY(SELECT DISTINCT e.name FROM agent_events e
              WHERE e.thread_ts = i.thread_ts AND e.kind = 'gate'
                AND e.name IN ('iteration-ceiling', 'deadline', 'scope-decline', 'unsafe-advice') ORDER BY e.name)
  FROM incidents i
 WHERE i.created_at >= now() - make_interval(days => $1::int)
   AND i.thread_ts IS NOT NULL AND i.parent_id IS NULL AND i.rca NOT LIKE 'Merged into%'
   AND EXISTS (SELECT 1 FROM agent_events e WHERE e.thread_ts = i.thread_ts)
 ORDER BY i.created_at DESC, i.id DESC
 LIMIT 300`

// ReplayCandidates lists the last `days` days' candidates, newest first, at most 300. Only a thread with a
// recorded trace is one: there is nothing to export without it.
func (s *Store) ReplayCandidates(ctx context.Context, days int) ([]ReplayCandidate, error) {
	out := []ReplayCandidate{}
	if s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, replayCandidatesSQL, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c ReplayCandidate
		if err := rows.Scan(&c.IncidentID, &c.ThreadTs, &c.Alertname, &c.Namespace, &c.CreatedAt, &c.Confirmed, &c.Rejected, &c.NotFixed, &c.Gates); err != nil {
			return nil, err
		}
		if c.Gates == nil {
			c.Gates = []string{}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
