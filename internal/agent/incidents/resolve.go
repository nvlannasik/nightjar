package incidents

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// DefaultOpenForGroupHours is OpenForGroup's cap in TS: a row left open by a missed resolve must not
// keep that alert from ever being investigated again.
const DefaultOpenForGroupHours = 72

// MarkResolved closes the newest unresolved incident of this alert (+ namespace) and returns its
// Slack thread, by "alertmanager". See MarkResolvedBy.
func (s *Store) MarkResolved(ctx context.Context, scope *Scope, labels map[string]string) (*ResolvedThread, error) {
	return s.MarkResolvedBy(ctx, scope, labels, "alertmanager")
}

// ResolveIncident is DevOpsAgent.resolveIncident: MarkResolved scoped to the alert's cluster, an
// unlabelled alert to the local one (so it closes the NULL-cluster row an unlabelled store wrote).
func (s *Store) ResolveIncident(ctx context.Context, labels map[string]string) (*ResolvedThread, error) {
	return s.MarkResolved(ctx, ResolveScope(labels, s.reg), labels)
}

// MarkResolvedBy is markResolved: ONE `UPDATE … RETURNING`, so with several replicas (or a retried
// webhook) exactly one caller gets the row and exactly one pod posts the checkmark. `by` is who set
// the status ('alertmanager', 'reconciler', or a Slack user id). A non-nil scope also matches the
// cluster (dev and stg share alertnames; a NULL row is the local one).
//
// Deliberate tightening of the TS statement: the outer WHERE also carries `resolved_at IS NULL`. In
// TS only the subselect had it, and a second concurrent UPDATE that waited on the first's row lock
// re-checked only `id = <the subselect's already-evaluated id>`, so both callers could be handed the
// row. With the predicate repeated the loser re-checks it against the committed row and gets nothing.
func (s *Store) MarkResolvedBy(ctx context.Context, scope *Scope, labels map[string]string, by string) (*ResolvedThread, error) {
	alertname := labels["alertname"]
	if s.pool == nil || alertname == "" {
		return nil, nil
	}
	sql := `UPDATE incidents SET resolved_at = now(), resolved_by = $3, cleared_seen_at = NULL
          WHERE resolved_at IS NULL AND id = (
            SELECT id FROM incidents
             WHERE alertname = $1 AND namespace IS NOT DISTINCT FROM $2 AND resolved_at IS NULL`
	args := []any{alertname, nsParam(labels), by}
	if scope != nil {
		sql += `
               AND COALESCE(cluster, $4::text) IS NOT DISTINCT FROM $5::text`
		args = append(args, scope.Local, scope.Cluster)
	}
	sql += `
             ORDER BY created_at DESC LIMIT 1)
          RETURNING id, channel, thread_ts, assessed_severity, (root_cause IS NOT NULL AND root_cause <> '') AS has_cause`
	var r ResolvedThread
	var channel, thread, assessed *string
	err := s.pool.QueryRow(ctx, sql, args...).Scan(&r.ID, &channel, &thread, &assessed, &r.HasRootCause)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if channel == nil || thread == nil || *channel == "" || *thread == "" {
		return nil, nil // closed, but there is no thread to tell
	}
	r.Channel, r.ThreadTs, r.AssessedSeverity = *channel, *thread, str(assessed)
	return &r, nil
}

// group finds the newest top-level incident with exactly these group labels (jsonb equality ignores
// key order, and the labels carry the cluster, node and pod, so a different one never matches).
func (s *Store) group(ctx context.Context, sql string, labels map[string]string, n int) (*GroupIncident, error) {
	if s.pool == nil {
		return nil, nil
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return nil, err
	}
	var g GroupIncident
	var channel, thread *string
	var at time.Time
	err = s.pool.QueryRow(ctx, sql, string(b), n).Scan(&g.ID, &channel, &thread, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if channel == nil || thread == nil || *channel == "" || *thread == "" {
		return nil, nil
	}
	g.Channel, g.ThreadTs, g.At = *channel, *thread, at
	return &g, nil
}

// RecentlyResolved is the newest incident for EXACTLY this group that resolved in the last
// withinMinutes: a flap, not a new incident.
func (s *Store) RecentlyResolved(ctx context.Context, groupLabels map[string]string, withinMinutes int) (*GroupIncident, error) {
	return s.group(ctx, `SELECT id, channel, thread_ts, resolved_at FROM incidents
          WHERE group_labels = $1::jsonb AND resolved_at > now() - make_interval(mins => $2) AND `+topLevel+`
          ORDER BY resolved_at DESC LIMIT 1`, groupLabels, withinMinutes)
}

// OpenForGroup is the newest incident for EXACTLY this group that is still OPEN, opened within
// maxHours: the alert has been firing all along, past the dedup claim, and must not be investigated
// again from scratch (FluxControllerDown, six incidents ~13 h apart, 2026-11-21..23).
func (s *Store) OpenForGroup(ctx context.Context, groupLabels map[string]string, maxHours int) (*GroupIncident, error) {
	return s.group(ctx, `SELECT id, channel, thread_ts, created_at FROM incidents
          WHERE group_labels = $1::jsonb AND resolved_at IS NULL AND `+topLevel+`
            AND created_at > now() - make_interval(hours => $2)
          ORDER BY id DESC LIMIT 1`, groupLabels, maxHours)
}

// OpenRelatable is the open top-level incidents of a namespace within sinceMinutes: the candidates a
// new alert group is matched against. TOP_LEVEL excludes children (a child IS a match already made).
func (s *Store) OpenRelatable(ctx context.Context, namespace string, sinceMinutes int, scope *Scope) ([]OpenIncident, error) {
	if s.pool == nil {
		return nil, nil
	}
	sql := `SELECT id, channel, thread_ts, alertname, namespace, subjects, created_at, alert_started_at
           FROM incidents
          WHERE namespace = $1 AND resolved_at IS NULL AND ` + topLevel + `
            AND created_at > now() - ($2::int * interval '1 minute')`
	args := []any{namespace, sinceMinutes}
	if scope != nil {
		sql += `
            AND COALESCE(cluster, $3::text) IS NOT DISTINCT FROM $4::text`
		args = append(args, scope.Local, scope.Cluster)
	}
	rows, err := s.pool.Query(ctx, sql+`
          ORDER BY created_at DESC LIMIT 20`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenIncident
	for rows.Next() {
		var o OpenIncident
		var channel, thread, ns *string
		var created time.Time
		var started *time.Time
		if err := rows.Scan(&o.ID, &channel, &thread, &o.Alertname, &ns, &o.Subjects, &created, &started); err != nil {
			return nil, err
		}
		o.Channel, o.ThreadTs, o.Namespace = str(channel), str(thread), str(ns)
		o.StartedAt = ms(startOr(started, created)) // pre-013 rows have no alert_started_at
		if o.Subjects == nil {
			o.Subjects = []string{}
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func startOr(started *time.Time, created time.Time) time.Time {
	if started != nil {
		return *started
	}
	return created
}

// OpenWithLabels is the open top-level incidents of the last sinceMinutes in any namespace, with
// their group labels (correlation reads its keys, cert-manager family and node, out of them).
func (s *Store) OpenWithLabels(ctx context.Context, sinceMinutes int, scope *Scope) ([]OpenLabels, error) {
	if s.pool == nil {
		return nil, nil
	}
	sql := `SELECT channel, thread_ts, alertname, namespace, group_labels, created_at, alert_started_at
           FROM incidents
          WHERE resolved_at IS NULL AND ` + topLevel + ` AND group_labels IS NOT NULL
            AND created_at > now() - ($1::int * interval '1 minute')`
	args := []any{sinceMinutes}
	if scope != nil {
		sql += `
            AND COALESCE(cluster, $2::text) IS NOT DISTINCT FROM $3::text`
		args = append(args, scope.Local, scope.Cluster)
	}
	rows, err := s.pool.Query(ctx, sql+`
          ORDER BY created_at DESC LIMIT 50`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenLabels
	for rows.Next() {
		var o OpenLabels
		var channel, thread, ns *string
		var created time.Time
		var started *time.Time
		if err := rows.Scan(&channel, &thread, &o.Alertname, &ns, &o.GroupLabels, &created, &started); err != nil {
			return nil, err
		}
		if str(channel) == "" || str(thread) == "" { // JS filter(r => r.channel && r.thread_ts)
			continue
		}
		o.Channel, o.ThreadTs, o.Namespace = *channel, *thread, str(ns)
		o.StartedAt = ms(startOr(started, created))
		out = append(out, o)
	}
	return out, rows.Err()
}

// ms is a timestamp as epoch milliseconds.
func ms(t time.Time) int64 { return t.UnixMilli() }
