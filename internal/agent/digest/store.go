package digest

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

// Store is the Postgres side of the daily digest (migrations 022, 026): the per-day claim, the text
// kept for the dashboard's archive, and the incident counts the digest reports. With no pool no claim
// is ever won and every read is nil.
type Store struct{ pool *pgxpool.Pool }

// NewStore wraps pool, which may be nil.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Enabled is whether there is a database to claim days in.
func (s *Store) Enabled() bool { return s.pool != nil }

// Claim claims day (YYYY-MM-DD) for this replica: true for exactly one caller per day, ever. The
// INSERT that creates the row IS the claim, a single statement.
func (s *Store) Claim(ctx context.Context, day, channel string) (bool, error) {
	if s.pool == nil {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO daily_digests (day, channel) VALUES ($1::text::date, $2) ON CONFLICT (day) DO NOTHING`, day, channel)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// Posted records the Slack message the day became, and its text.
func (s *Store) Posted(ctx context.Context, day, ts, text string) error {
	if s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE daily_digests SET ts = $2, text = $3 WHERE day = $1::text::date`, day, ts, text)
	return err
}

// IncidentCounts: top-level investigations started in the last `hours`, by alert group; minCount
// keeps only the repeaters. Nil, nil with no pool.
func (s *Store) IncidentCounts(ctx context.Context, hours, minCount int) ([]IncidentCount, error) {
	if s.pool == nil {
		return nil, nil
	}
	// How long each lasted (alert start to resolve), how many cleared within 30 min and how many
	// ended in an applied fix: what TuningHint reads.
	top := strings.NewReplacer("parent_id", "i.parent_id", "rca", "i.rca").Replace(incidents.TopLevel)
	rows, err := s.pool.Query(ctx,
		`SELECT i.alertname, i.namespace, i.cluster, count(DISTINCT i.id)::int AS n,
              (count(DISTINCT i.id) FILTER (WHERE i.resolved_at IS NULL))::int AS open,
              (count(DISTINCT i.id) FILTER (WHERE i.resolved_at IS NOT NULL))::int AS resolved,
              (count(DISTINCT i.id) FILTER (WHERE i.resolved_at - COALESCE(i.alert_started_at, i.created_at) < interval '30 minutes'))::int AS quick,
              percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM i.resolved_at - COALESCE(i.alert_started_at, i.created_at)) / 60) AS median_min,
              count(DISTINCT r.incident_id)::int AS acted
         FROM incidents i LEFT JOIN remediations r ON r.incident_id = i.id AND r.status = 'succeeded'
        WHERE i.created_at > now() - make_interval(hours => $1) AND `+top+`
        GROUP BY i.alertname, i.namespace, i.cluster HAVING count(DISTINCT i.id) >= $2
        ORDER BY n DESC, i.alertname LIMIT 20`, hours, minCount)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IncidentCount{}
	for rows.Next() {
		var c IncidentCount
		var median *float64
		if err := rows.Scan(&c.Alertname, &c.Namespace, &c.Cluster, &c.Count, &c.Open, &c.Resolved, &c.Quick, &median, &c.Acted); err != nil {
			return nil, err
		}
		if median != nil {
			m := int(math.Floor(*median + 0.5))
			c.MedianMinutes = &m
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// OpenTotal is the number of top-level incidents still open, any age. Nil, nil with no pool.
func (s *Store) OpenTotal(ctx context.Context) (*int, error) {
	if s.pool == nil {
		return nil, nil
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM incidents WHERE resolved_at IS NULL AND `+incidents.TopLevel).Scan(&n); err != nil {
		return nil, err
	}
	return &n, nil
}

// Entry is one day's digest as it went to Slack; PostedAt is when the day was claimed.
type Entry struct {
	Day, Text string
	PostedAt  time.Time
}

// Archive is the digests that have a text, newest day first, at most 30 (TS digests()). A day whose post
// failed has none and is absent. Never nil.
func (s *Store) Archive(ctx context.Context) ([]Entry, error) {
	out := []Entry{}
	if s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT day::text, text, claimed_at FROM daily_digests WHERE text IS NOT NULL ORDER BY day DESC LIMIT 30`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Entry
		if err := rows.Scan(&p.Day, &p.Text, &p.PostedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
