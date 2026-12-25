package overview

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/pkg/db"
)

// Every statement takes $1 = the window's length in hours and $2 = the instant it is measured from, and
// reads incidents and the rest from $2 - $1 hours on. Nothing is spliced into the text: $3 is the bucket.
const (
	// The series is made of every bucket in the window, not only those with an incident: grouping the incidents
	// alone skipped empty days and the line drew a slope across them. It runs on timestamp without a zone (the
	// zone's wall clock, $4) because generate_series on timestamptz steps a '1 day' interval in the SESSION's
	// zone, and a day of a zone with DST is 23 or 25 hours: stepping the wall clock is stepping calendar days.
	// The first column is the wall time the other series statements are joined on, the second its instant.
	qSeries = `SELECT b.d, b.d AT TIME ZONE $4, count(i.id)::int,
	       count(i.id) FILTER (WHERE lower(i.severity) = 'critical')::int,
	       count(i.id) FILTER (WHERE lower(i.severity) IN ('warning', 'high'))::int,
	       count(i.resolved_at)::int,
	       (extract(epoch FROM avg(i.resolved_at - i.alert_started_at) FILTER (WHERE i.resolved_at >= i.alert_started_at)) * 1000)::float8
	  FROM generate_series(date_trunc($3, ($2::timestamptz - make_interval(hours => $1)) AT TIME ZONE $4),
	                       date_trunc($3, $2::timestamptz AT TIME ZONE $4), ('1 ' || $3)::interval) AS b(d)
	  LEFT JOIN incidents i ON date_trunc($3, i.created_at AT TIME ZONE $4) = b.d
	                       AND i.created_at >= $2::timestamptz - make_interval(hours => $1)
	 GROUP BY 1 ORDER BY 1 LIMIT 32`

	// Checks and tokens of a bucket: the same bucketing, joined to the series in Go by the wall time.
	qSeriesChecks = `SELECT date_trunc($3, created_at AT TIME ZONE $4),
	       count(*) FILTER (WHERE verdict IS NOT NULL AND verdict <> 'inconclusive')::int, count(*) FILTER (WHERE verdict = 'recovered')::int
	  FROM remediation_checks WHERE created_at >= $2::timestamptz - make_interval(hours => $1) GROUP BY 1`

	// No LIMIT: the window's by_backend is capped at 20 lines, the series is not.
	qSeriesTokens = `SELECT date_trunc($3, created_at AT TIME ZONE $4), coalesce(backend, 'unknown'),
	       coalesce(sum(input_tokens), 0)::bigint, coalesce(sum(output_tokens), 0)::bigint, coalesce(sum(cache_read_tokens), 0)::bigint
	  FROM llm_usage WHERE created_at >= $2::timestamptz - make_interval(hours => $1) GROUP BY 1, 2 ORDER BY 1, 2`

	qTotals = `SELECT count(*)::int, count(resolved_at)::int,
	       (extract(epoch FROM avg(resolved_at - alert_started_at) FILTER (WHERE resolved_at >= alert_started_at)) * 1000)::float8
	  FROM incidents WHERE created_at >= $2::timestamptz - make_interval(hours => $1)`

	// The window before: >= 2W ago AND < W ago shares no row with the current one.
	qPrevious = `SELECT count(*)::int, count(*) FILTER (WHERE resolved_at IS NULL)::int,
	       (extract(epoch FROM avg(resolved_at - alert_started_at) FILTER (WHERE resolved_at >= alert_started_at)) * 1000)::float8,
	       (SELECT count(*)::int FROM incident_feedback
	         WHERE created_at >= $2::timestamptz - make_interval(hours => 2 * $1)
	           AND created_at <  $2::timestamptz - make_interval(hours => $1))
	  FROM incidents
	 WHERE created_at >= $2::timestamptz - make_interval(hours => 2 * $1)
	   AND created_at <  $2::timestamptz - make_interval(hours => $1)`

	// severity is free text out of an alert label: the cap keeps a misconfigured rule from growing the answer.
	qSeverity = `SELECT coalesce(severity, 'unknown'), count(*)::int FROM incidents
	  WHERE created_at >= $2::timestamptz - make_interval(hours => $1)
	  GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 20`

	qRecurring = `SELECT alertname, namespace, count(*)::int, max(created_at) FROM incidents
	  WHERE created_at >= $2::timestamptz - make_interval(hours => $1)
	  GROUP BY alertname, namespace ORDER BY 3 DESC, 4 DESC, alertname LIMIT 10`

	// The incidents of qTotals, each under its cause: a merged alert (parent_id) under its parent's, as it never has its own.
	// last_seen is the newest created_at, as qRecurring's.
	qCauses = `SELECT ec.id, ec.label, count(*)::int, count(DISTINCT i.alertname)::int, max(i.created_at)
	  FROM incidents i LEFT JOIN incidents p ON p.id = i.parent_id
	  JOIN causes ec ON ec.id = CASE WHEN i.parent_id IS NULL THEN i.cause_id ELSE p.cause_id END
	 WHERE i.created_at >= $2::timestamptz - make_interval(hours => $1)
	 GROUP BY ec.id, ec.label ORDER BY 3 DESC, 5 DESC, ec.id LIMIT 5`

	qWithoutCause = `SELECT count(*)::int FROM incidents i LEFT JOIN incidents p ON p.id = i.parent_id
	 WHERE i.created_at >= $2::timestamptz - make_interval(hours => $1)
	   AND (CASE WHEN i.parent_id IS NULL THEN i.cause_id ELSE p.cause_id END) IS NULL`

	qRemediations = `SELECT count(*) FILTER (WHERE status = 'succeeded')::int, count(*) FILTER (WHERE status = 'failed')::int
	  FROM remediations WHERE created_at >= $2::timestamptz - make_interval(hours => $1)`

	// A check belongs to the window its own created_at falls in, like the counts beside it.
	qVerdicts = `SELECT count(*) FILTER (WHERE verdict = 'recovered')::int, count(*) FILTER (WHERE verdict = 'unchanged')::int,
	       count(*) FILTER (WHERE verdict = 'worse')::int, count(*) FILTER (WHERE verdict = 'inconclusive')::int,
	       count(*) FILTER (WHERE verdict IS NULL AND status IN ('pending', 'running', 'awaiting'))::int
	  FROM remediation_checks WHERE created_at >= $2::timestamptz - make_interval(hours => $1)`

	qFeedback = `SELECT count(*)::int, count(*) FILTER (WHERE outcome = 'resolved')::int
	  FROM incident_feedback WHERE created_at >= $2::timestamptz - make_interval(hours => $1)`

	qTokens = `SELECT count(*)::int, coalesce(sum(input_tokens), 0)::bigint, coalesce(sum(output_tokens), 0)::bigint,
	       coalesce(sum(cache_read_tokens), 0)::bigint, coalesce(sum(cache_creation_tokens), 0)::bigint
	  FROM llm_usage WHERE created_at >= $2::timestamptz - make_interval(hours => $1)`

	// backend AND model: one backend can be re-pointed at a new model mid-window, and merging them hides it.
	qLines = `SELECT coalesce(backend, 'unknown'), coalesce(model, 'unknown'), count(*)::int,
	       coalesce(sum(input_tokens), 0)::bigint, coalesce(sum(output_tokens), 0)::bigint,
	       coalesce(sum(cache_read_tokens), 0)::bigint, coalesce(sum(cache_creation_tokens), 0)::bigint
	  FROM llm_usage WHERE created_at >= $2::timestamptz - make_interval(hours => $1)
	 GROUP BY 1, 2 ORDER BY sum(input_tokens) + sum(output_tokens) DESC, 1, 2 LIMIT 20`
)

// read queues every statement in the order scan reads them back, and runs them as one batch in one snapshot.
func (s *Store) read(ctx context.Context, sp spec, zone string, o *Overview) error {
	args := []any{sp.hours, s.now(), sp.bucket, zone}
	b := &pgx.Batch{}
	b.Queue(qSeries, args...)
	b.Queue(qSeriesChecks, args...)
	b.Queue(qSeriesTokens, args...)
	for _, q := range []string{qTotals, qPrevious, qSeverity, qRecurring, qCauses, qWithoutCause, qRemediations, qVerdicts, qFeedback, qTokens, qLines} {
		b.Queue(q, args[:2]...)
	}
	return db.ReadOnly(ctx, s.pool, b, func(br pgx.BatchResults) error { return scan(br, o) })
}

// scan reads the results in queue order; the first failure ends it.
func scan(br pgx.BatchResults, o *Overview) error {
	if err := scanSeries(br, o); err != nil {
		return err
	}
	if err := br.QueryRow().Scan(&o.Total, &o.Resolved, &o.MTTRMs); err != nil {
		return err
	}
	p := &o.Previous
	if err := br.QueryRow().Scan(&p.Total, &p.Open, &p.MTTRMs, &p.FeedbackTotal); err != nil {
		return err
	}
	if err := each(br, func(r pgx.Rows) error {
		var c SeverityCount
		err := r.Scan(&c.Severity, &c.Count)
		o.Severity = append(o.Severity, c)
		return err
	}); err != nil {
		return err
	}
	if err := each(br, func(r pgx.Rows) error {
		var c Recurring
		err := r.Scan(&c.Alertname, &c.Namespace, &c.Count, &c.LastSeen)
		o.Recurring = append(o.Recurring, c)
		return err
	}); err != nil {
		return err
	}
	if err := each(br, func(r pgx.Rows) error {
		var c Cause
		err := r.Scan(&c.ID, &c.Label, &c.Incidents, &c.Alerts, &c.LastSeen)
		o.Causes = append(o.Causes, c)
		return err
	}); err != nil {
		return err
	}
	if err := br.QueryRow().Scan(&o.WithoutCause); err != nil {
		return err
	}
	v, t := &o.Verdicts, &o.Tokens
	if err := br.QueryRow().Scan(&o.Remediations.Succeeded, &o.Remediations.Failed); err != nil {
		return err
	}
	if err := br.QueryRow().Scan(&v.Recovered, &v.Unchanged, &v.Worse, &v.Inconclusive, &v.Pending); err != nil {
		return err
	}
	if err := br.QueryRow().Scan(&o.Feedback.Total, &o.Feedback.Resolved); err != nil {
		return err
	}
	if err := br.QueryRow().Scan(&t.Calls, &t.Input, &t.Output, &t.CacheRead, &t.CacheCreation); err != nil {
		return err
	}
	return each(br, func(r pgx.Rows) error {
		var l usage.Line
		err := r.Scan(&l.Backend, &l.Model, &l.Calls, &l.Input, &l.Output, &l.CacheRead, &l.CacheCreation)
		t.ByBackend = append(t.ByBackend, l)
		return err
	})
}

// each runs row for every row of the batch's next result.
func each(br pgx.BatchResults, row func(pgx.Rows) error) error {
	rows, err := br.Query()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// scanSeries reads the three series statements: the buckets, then their checks and tokens filed under the wall
// time of the bucket they belong to. A row of no bucket (created after the instant the window is measured
// from) is dropped, as the bucket count is.
func scanSeries(br pgx.BatchResults, o *Overview) error {
	var walls []time.Time
	if err := each(br, func(r pgx.Rows) error {
		var wall time.Time
		var p Point
		if err := r.Scan(&wall, &p.At, &p.Count, &p.Critical, &p.Warning, &p.Resolved, &p.MTTRMs); err != nil {
			return err
		}
		p.At, p.Lower, p.Backends = p.At.UTC(), p.Count-p.Critical-p.Warning, []BackendTokens{}
		walls = append(walls, wall)
		o.Series = append(o.Series, p)
		return nil
	}); err != nil {
		return err
	}
	at := func(wall time.Time) *Point {
		if i := slices.IndexFunc(walls, wall.Equal); i >= 0 {
			return &o.Series[i]
		}
		return nil
	}
	if err := each(br, func(r pgx.Rows) error {
		var wall time.Time
		var checked, held int
		if err := r.Scan(&wall, &checked, &held); err != nil {
			return err
		}
		if p := at(wall); p != nil {
			p.Checked, p.Held = checked, held
		}
		return nil
	}); err != nil {
		return err
	}
	return each(br, func(r pgx.Rows) error {
		var wall time.Time
		var b BackendTokens
		if err := r.Scan(&wall, &b.Backend, &b.Input, &b.Output, &b.CacheRead); err != nil {
			return err
		}
		if p := at(wall); p != nil {
			p.Tokens += b.Input + b.Output
			p.Backends = append(p.Backends, b)
		}
		return nil
	})
}
