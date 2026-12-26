package postmortem

import (
	"context"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

// Summary is one line of the postmortems list: the incident's newest draft, never its markdown.
type Summary struct {
	IncidentID           int64
	Alertname            string
	Headline             *string // as the incidents list says it: a merged alert shows its parent's
	Namespace, Severity  *string
	RequestedBy, Backend *string
	CreatedAt            time.Time
	Revisions            int // drafts the incident has, this one included
}

// List is the newest draft of every incident that has one, newest first, at most 100 (TS postmortems()).
// An incident with no row in incidents cannot have one (the draft's foreign key), so the join drops nothing.
func (s *Store) List(ctx context.Context) ([]Summary, error) {
	out := []Summary{}
	if s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT p.incident_id, incidents.alertname, `+incidents.HeadlineCol+`, incidents.namespace, incidents.severity, p.requested_by, p.backend, p.created_at, p.revisions
		   FROM (SELECT DISTINCT ON (incident_id) incident_id, requested_by, backend, created_at,
		                count(*) OVER (PARTITION BY incident_id)::int AS revisions
		           FROM postmortems ORDER BY incident_id, created_at DESC, id DESC) p
		   JOIN incidents ON incidents.id = p.incident_id `+incidents.CauseJoin+`
		  ORDER BY p.created_at DESC, p.incident_id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Summary
		if err := rows.Scan(&m.IncidentID, &m.Alertname, &m.Headline, &m.Namespace, &m.Severity, &m.RequestedBy, &m.Backend, &m.CreatedAt, &m.Revisions); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
