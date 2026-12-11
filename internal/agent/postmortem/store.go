package postmortem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Store is the postmortems table (migration 015) plus the Postgres reads a draft's facts come from.
// A nil pool is the no-op TS runs with before Postgres is wired.
type Store struct{ pool *pgxpool.Pool }

// NewStore wraps pool, which may be nil.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// ErrNoDatabase is Store on a Store with no pool: nothing was stored.
var ErrNoDatabase = errors.New("postmortem: no database")

// Draft is the newest stored draft of an incident.
type Draft struct {
	ID          int64
	CreatedAt   string
	RequestedBy *string
	Backend     *string
	Markdown    string
}

// iso is the ISO string JS toISOString writes; the zero time (a NULL column) is "".
func iso(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return jsstr.ISOString(*t)
}

func isoReq(t time.Time) string {
	if t.IsZero() {
		return iso(&time.Time{})
	}
	return iso(&t)
}

func (s *Store) log(ctx context.Context) *slog.Logger { return logger.FromContext(ctx) }

// Store keeps one row per regeneration, never overwriting. requestedBy "" is NULL (the automatic
// path names nobody). A failure is logged and returned: the caller says "not stored".
func (s *Store) Store(ctx context.Context, incidentID int64, requestedBy, markdown, backend string) (int64, error) {
	if s.pool == nil {
		return 0, ErrNoDatabase
	}
	var by *string
	if requestedBy != "" {
		by = &requestedBy
	}
	var id int64
	// The same cleaner the trace recorder and the incident store use before a write: a model's reply
	// can carry a NUL or invalid UTF-8 from log text it quoted, which would fail the insert.
	err := s.pool.QueryRow(ctx,
		`INSERT INTO postmortems (incident_id, requested_by, backend, markdown) VALUES ($1, $2, $3, $4) RETURNING id`,
		incidentID, by, backend, trace.CleanDeep(markdown)).Scan(&id)
	if err != nil {
		s.log(ctx).Error(fmt.Sprintf("[postmortem] store failed for incident %d", incidentID), "err", err)
		return 0, err
	}
	return id, nil
}

// Latest is the newest draft, nil when there is none (or no database).
func (s *Store) Latest(ctx context.Context, incidentID int64) (*Draft, error) {
	if s.pool == nil {
		return nil, nil
	}
	var d Draft
	var at time.Time
	err := s.pool.QueryRow(ctx,
		`SELECT id, created_at, requested_by, backend, markdown FROM postmortems
          WHERE incident_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, incidentID).
		Scan(&d.ID, &at, &d.RequestedBy, &d.Backend, &d.Markdown)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		s.log(ctx).Error(fmt.Sprintf("[postmortem] latest failed for incident %d", incidentID), "err", err)
		return nil, err
	}
	d.CreatedAt = isoReq(at)
	return &d, nil
}

// Exists is whether an incident has a draft; an unreadable table counts as none, as TS.
func (s *Store) Exists(ctx context.Context, incidentID int64) bool {
	if s.pool == nil {
		return false
	}
	var one int
	err := s.pool.QueryRow(ctx, `SELECT 1 FROM postmortems WHERE incident_id = $1 LIMIT 1`, incidentID).Scan(&one)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.log(ctx).Error(fmt.Sprintf("[postmortem] exists failed for incident %d", incidentID), "err", err)
	}
	return err == nil
}

// Facts gathers everything the draft is built from, best effort: the incident row's own read is the
// one failure that returns an error (no draft without it); a missing incident is (nil, nil); every
// other source that fails is named in Unavailable and the rest still comes back. Humans is not this
// package's to fill: the Slack thread is the app's, not Postgres'.
func (s *Store) Facts(ctx context.Context, incidentID int64) (*Facts, error) {
	if s.pool == nil {
		return nil, nil
	}
	f := Facts{Remediations: []Remediation{}, Related: []Related{}, Confirmed: []Confirmed{}, Humans: []string{}, Unavailable: []string{}}
	var threadTs *string
	var changesRaw []byte
	var started, resolved *time.Time
	var created time.Time
	var resolvedBy *string
	i := &f.Incident
	err := s.pool.QueryRow(ctx,
		`SELECT id, alertname, namespace, severity, assessed_severity, alert_started_at, created_at,
                resolved_at, resolved_by, root_cause, rca, changes, thread_ts
           FROM incidents WHERE id = $1`, incidentID).
		Scan(&i.ID, &i.Alertname, &i.Namespace, &i.Severity, &i.AssessedSeverity, &started, &created,
			&resolved, &resolvedBy, &i.RootCause, &i.RCA, &changesRaw, &threadTs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		s.log(ctx).Warn(fmt.Sprintf("[postmortem] incident row read failed for %d", incidentID), "err", err)
		return nil, err
	}
	i.AlertStartedAt, i.CreatedAt, i.ResolvedAt = iso(started), isoReq(created), iso(resolved)
	if resolvedBy != nil {
		i.ResolvedBy = *resolvedBy
	}
	s.remediations(ctx, incidentID, &f)
	s.related(ctx, incidentID, &f)
	s.confirmed(ctx, incidentID, &f)
	s.investigation(ctx, threadTs, &f)
	// NULL on the row is not a failure (an incident with no namespace to scope a timeline to, or no
	// GitOps bridge); only a value that cannot be read at all is.
	if len(changesRaw) > 0 && string(changesRaw) != "null" {
		var ct changes.ChangeTimeline
		if err := json.Unmarshal(changesRaw, &ct); err != nil {
			f.Unavailable = append(f.Unavailable, "change timeline")
		} else {
			f.Changes = &ct
		}
	}
	return &f, nil
}

func (s *Store) fail(ctx context.Context, what string, id any, err error, f *Facts, name string) {
	s.log(ctx).Warn(fmt.Sprintf("[postmortem] %s read failed for %v", what, id), "err", err)
	f.Unavailable = append(f.Unavailable, name)
}

func (s *Store) remediations(ctx context.Context, id int64, f *Facts) {
	// The remediation + verification JOIN the dashboard's detail uses, narrowed to this incident.
	rows, err := s.pool.Query(ctx,
		`SELECT r.action, r.params->>'summary', r.status, r.approved_by, r.created_at, r.executed_at, r.result, c.verdict
           FROM remediations r LEFT JOIN remediation_checks c ON c.remediation_id = r.id
          WHERE r.incident_id = $1 ORDER BY r.created_at LIMIT 50`, id)
	if err == nil {
		defer rows.Close()
		var out []Remediation
		for rows.Next() {
			var r Remediation
			var summary, result *string
			var created time.Time
			var executed *time.Time
			if err = rows.Scan(&r.Action, &summary, &r.Status, &r.ApprovedBy, &created, &executed, &result, &r.Verdict); err != nil {
				break
			}
			r.Summary = "(remediation)"
			if summary != nil {
				r.Summary = *summary
			}
			if result != nil {
				r.Result = *result
			}
			r.CreatedAt, r.ExecutedAt = isoReq(created), iso(executed)
			out = append(out, r)
		}
		if err == nil {
			err = rows.Err()
		}
		if err == nil {
			f.Remediations = append(f.Remediations, out...)
			return
		}
	}
	s.fail(ctx, "remediations", fmt.Sprintf("incident %d", id), err, f, "remediations")
}

func (s *Store) related(ctx context.Context, id int64, f *Facts) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, alertname, subjects, created_at, resolved_at FROM incidents WHERE parent_id = $1 ORDER BY created_at`, id)
	if err == nil {
		defer rows.Close()
		var out []Related
		for rows.Next() {
			var r Related
			var created time.Time
			var resolved *time.Time
			if err = rows.Scan(&r.ID, &r.Alertname, &r.Subjects, &created, &resolved); err != nil {
				break
			}
			if r.Subjects == nil {
				r.Subjects = []string{}
			}
			r.CreatedAt, r.ResolvedAt = isoReq(created), iso(resolved)
			out = append(out, r)
		}
		if err == nil {
			err = rows.Err()
		}
		if err == nil {
			f.Related = append(f.Related, out...)
			return
		}
	}
	s.fail(ctx, "related alerts", fmt.Sprintf("incident %d", id), err, f, "related alerts")
}

func (s *Store) confirmed(ctx context.Context, id int64, f *Facts) {
	rows, err := s.pool.Query(ctx,
		`SELECT slack_user, confirmed_root_cause, action_taken, outcome, created_at
           FROM incident_feedback WHERE incident_id = $1 ORDER BY created_at`, id)
	if err == nil {
		defer rows.Close()
		var out []Confirmed
		for rows.Next() {
			var c Confirmed
			var at time.Time
			if err = rows.Scan(&c.By, &c.RootCause, &c.Action, &c.Outcome, &at); err != nil {
				break
			}
			c.At = isoReq(at)
			out = append(out, c)
		}
		if err == nil {
			err = rows.Err()
		}
		if err == nil {
			f.Confirmed = append(f.Confirmed, out...)
			return
		}
	}
	s.fail(ctx, "confirmed feedback", fmt.Sprintf("incident %d", id), err, f, "confirmed feedback")
}

// investigation is the first investigate run's start/end on the incident's OWN thread (never a
// delegate's `<thread>/sub-N`), matched by the run id every row of one run shares, not by
// chronological nearness: a re-investigated incident's thread can carry more than one start/end
// pair. No thread is an absence, not a failure.
func (s *Store) investigation(ctx context.Context, threadTs *string, f *Facts) {
	if threadTs == nil || *threadTs == "" {
		return
	}
	var started, ended *time.Time
	err := s.pool.QueryRow(ctx,
		`WITH first_start AS (
           SELECT payload->>'run' AS run, created_at FROM agent_events
            WHERE thread_ts = $1 AND kind = 'start' AND payload->>'phase' = 'investigate'
            ORDER BY id LIMIT 1
         )
         SELECT fs.created_at, e.created_at
           FROM first_start fs
           LEFT JOIN agent_events e ON e.thread_ts = $1 AND e.kind = 'end' AND e.payload->>'run' = fs.run
          ORDER BY e.id LIMIT 1`, *threadTs).Scan(&started, &ended)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		f.Investigation = &Investigation{}
	case err != nil:
		s.fail(ctx, "investigation trace", "thread "+*threadTs, err, f, "investigation trace")
	default:
		f.Investigation = &Investigation{StartedAt: iso(started), EndedAt: iso(ended)}
	}
}
