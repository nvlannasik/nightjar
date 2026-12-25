package incidents

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Detail is one incident's own row for the dashboard (TS dashboard/queries.ts detail()); the tables around it
// are the packages that own them.
type Detail struct {
	Row
	Confidence, Channel, ThreadTs *string
	RCA                           string
	ParentID                      *int64
	CauseOthers                   *int            // other top-level incidents of 30 days with this cause; nil without one
	Changes                       json.RawMessage // nil when NULL
}

// Child is a related alert correlate() filed under an incident.
type Child struct {
	ID         int64
	Alertname  string
	Subjects   []string
	CreatedAt  time.Time
	ResolvedAt *time.Time
	// AlertStartedAt is nil when not recorded.
	AlertStartedAt *time.Time
}

// FeedbackRow is what on-call confirmed about an incident.
type FeedbackRow struct {
	SlackUser, ConfirmedRootCause, ActionTaken, Outcome *string
	CreatedAt                                           time.Time
}

// Detail is nil, nil for an id that is no incident.
func (s *Store) Detail(ctx context.Context, id int64) (*Detail, error) {
	if s.pool == nil {
		return nil, nil
	}
	var local *string
	if s.reg.Local != "" {
		local = &s.reg.Local
	}
	var d Detail
	var cid *int64
	var clabel *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, alertname, namespace, COALESCE(cluster, $2::text), severity, root_cause, `+causeCols+`, `+causeOthersCol+`, created_at, resolved_at, alert_started_at,
		        confidence, channel, thread_ts, rca, parent_id, changes, `+progressCols+`
		   FROM incidents `+progressJoin+` `+causeJoin+` WHERE incidents.id = $1 LIMIT 1`, id, local).
		Scan(&d.ID, &d.Alertname, &d.Namespace, &d.Cluster, &d.Severity, &d.RootCause, &d.Headline, &cid, &clabel, &d.CauseOthers, &d.CreatedAt, &d.ResolvedAt, &d.AlertStartedAt,
			&d.Confidence, &d.Channel, &d.ThreadTs, &d.RCA, &d.ParentID, &d.Changes, &d.Progress.Stage, &d.Progress.Until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.Cause = causeOf(cid, clabel)
	return &d, nil
}

// Children are the rows filed under parentID, oldest first. Never the other direction: a child's own page
// does not list its siblings.
func (s *Store) Children(ctx context.Context, parentID int64) ([]Child, error) {
	out := []Child{}
	if s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, alertname, subjects, created_at, resolved_at, alert_started_at FROM incidents
		  WHERE parent_id = $1 ORDER BY created_at, id LIMIT 50`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c := Child{Subjects: []string{}}
		var subjects []string // jsonb NULL scans to nil
		if err := rows.Scan(&c.ID, &c.Alertname, &subjects, &c.CreatedAt, &c.ResolvedAt, &c.AlertStartedAt); err != nil {
			return nil, err
		}
		if subjects != nil {
			c.Subjects = subjects
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// FeedbackOf is the learn feature's human tier for one incident, oldest first.
func (s *Store) FeedbackOf(ctx context.Context, incidentID int64) ([]FeedbackRow, error) {
	out := []FeedbackRow{}
	if s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT slack_user, confirmed_root_cause, action_taken, outcome, created_at
		   FROM incident_feedback WHERE incident_id = $1 ORDER BY created_at, id LIMIT 50`, incidentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f FeedbackRow
		if err := rows.Scan(&f.SlackUser, &f.ConfirmedRootCause, &f.ActionTaken, &f.Outcome, &f.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
