// Package summary gives an incident a headline a person would say and a cause several incidents can
// share, with one small model call after its analysis is stored. Nothing else in the agent reads either
// value: they are for people, never an input to an investigation, a proposal or recall.
package summary

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

// Summary is what one call gave. Empty and nil: left out.
type Summary struct {
	Headline   string
	CauseID    *int64 // a cause that was offered
	CauseLabel string // a new one (or the same words as an existing one: that one)
}

// Cause is one row of causes with the last time an incident of the window was behind it.
type Cause struct {
	ID    int64
	Label string
}

// ErrGone is Save on an incident that no longer exists.
var ErrGone = errors.New("summary: the incident is gone")

// Store reads and writes causes and the two columns on incidents. A nil pool makes it inert.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Recent is the causes of incidents of the last days, by last use, at most limit.
func (s *Store) Recent(ctx context.Context, days, limit int) ([]Cause, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT c.id, c.label FROM causes c JOIN incidents i ON i.cause_id = c.id
		  WHERE i.created_at > now() - make_interval(days => $1)
		  GROUP BY c.id, c.label ORDER BY max(i.created_at) DESC, c.id DESC LIMIT $2`, days, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Cause
	for rows.Next() {
		var c Cause
		if err := rows.Scan(&c.ID, &c.Label); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Save replaces the incident's headline and cause in one transaction. A new label becomes a row once:
// the unique index on lower(label) decides when two summaries race, and the upsert hands back the id.
func (s *Store) Save(ctx context.Context, incidentID int64, sum Summary) error {
	if s == nil || s.pool == nil {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cause := sum.CauseID
	if label := strings.TrimSpace(sum.CauseLabel); label != "" {
		var id int64
		// DO UPDATE with a no-op so RETURNING answers on a conflict too.
		if err := tx.QueryRow(ctx, `INSERT INTO causes (label) VALUES ($1)
			ON CONFLICT (lower(label)) DO UPDATE SET label = causes.label RETURNING id`, label).Scan(&id); err != nil {
			return err
		}
		cause = &id
	}
	var headline *string
	if sum.Headline != "" {
		headline = &sum.Headline
	}
	tag, err := tx.Exec(ctx, `UPDATE incidents SET headline = $2, cause_id = $3 WHERE id = $1`, incidentID, headline, cause)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrGone
	}
	return tx.Commit(ctx)
}

// Missing is the top-level incidents of the last days that have neither a headline nor a cause, oldest
// first, so an early one's label is there for the later ones to reuse.
func (s *Store) Missing(ctx context.Context, days int) ([]int64, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id FROM incidents WHERE headline IS NULL AND cause_id IS NULL AND `+incidents.TopLevel+`
		   AND created_at > now() - make_interval(days => $1) ORDER BY id`, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// row is what a summary reads of an incident.
type row struct {
	Alertname, Namespace, Cluster, Thread, RCA, Confidence string
	Labels                                                 map[string]string
	Child                                                  bool
}

// read is the incident's row; ErrGone when there is none.
func (s *Store) read(ctx context.Context, id int64) (row, error) {
	var r row
	var ns, cl, th, conf *string
	var labels []byte
	var parent *int64
	err := s.pool.QueryRow(ctx, `SELECT alertname, namespace, cluster, thread_ts, rca, confidence, group_labels, parent_id FROM incidents WHERE id = $1`, id).
		Scan(&r.Alertname, &ns, &cl, &th, &r.RCA, &conf, &labels, &parent)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrGone
	}
	if err != nil {
		return r, err
	}
	r.Namespace, r.Cluster, r.Thread, r.Confidence = deref(ns), deref(cl), deref(th), deref(conf)
	_ = json.Unmarshal(labels, &r.Labels) // labels are context for the check; none is no harm
	r.Child = parent != nil || strings.HasPrefix(r.RCA, "Merged into")
	return r, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
