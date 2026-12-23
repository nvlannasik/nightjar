package remediation

import (
	"context"
	"time"
)

// Record is one remediation as the dashboard shows it. The check is an annotation: a card never approved has
// none, one approved seconds ago has a check that has not run.
type Record struct {
	ID                 int64
	Action, Status     string
	Params             map[string]any // without backupManifest
	HasBackup          bool
	ApprovedBy, Result *string
	CreatedAt          time.Time
	ExecutedAt         *time.Time
	Check              *CheckRecord // nil: none was ever scheduled
}

// CheckRecord is a remediation's post-execution check (migration 006).
type CheckRecord struct {
	Status           string
	Verdict, Detail  *string
	CheckedAt, DueAt *time.Time
}

// ForIncident is the incident's remediations, oldest first. The backup manifest (a deleted object's whole
// content, a ConfigMap's data included) is cut out in SQL, so it never leaves the database. The same manifest is
// the first thing in k8s_delete_orphan's stored result, so a result that names one is withheld whole, and
// HasBackup holds when either column has it (a failed SaveBackup leaves it only in the result).
func (s *Store) ForIncident(ctx context.Context, incidentID int64) ([]Record, error) {
	out := []Record{}
	if s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT r.id, r.action, r.params - 'backupManifest', r.params ? 'backupManifest' OR position('backupManifest' in COALESCE(r.result, '')) > 0, r.status, r.approved_by,
		        CASE WHEN position('backupManifest' in COALESCE(r.result, '')) > 0 THEN NULL ELSE r.result END,
		        r.created_at, r.executed_at, c.status, c.verdict, c.detail, c.checked_at, c.due_at
		   FROM remediations r LEFT JOIN remediation_checks c ON c.remediation_id = r.id
		  WHERE r.incident_id = $1 ORDER BY r.created_at, r.id LIMIT 50`, incidentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Record
		var c CheckRecord
		var checkStatus *string
		if err := rows.Scan(&r.ID, &r.Action, &r.Params, &r.HasBackup, &r.Status, &r.ApprovedBy, &r.Result, &r.CreatedAt,
			&r.ExecutedAt, &checkStatus, &c.Verdict, &c.Detail, &c.CheckedAt, &c.DueAt); err != nil {
			return nil, err
		}
		if checkStatus != nil {
			c.Status = *checkStatus
			r.Check = &c
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Decisions is what one person did to remediation cards in the last 30 days. approved_by holds the decider for
// a rejection too; an expired card has none and is not counted. Only an approval has a decision time.
type Decisions struct {
	User               string
	Approved, Rejected int
	LastApproval       *time.Time
}

// maxDeciders bounds the list; a deployment has a handful of people, and an old row may hold anything.
const maxDeciders = 200

// DecisionsByUser is the last 30 days of approve and reject clicks per decider, the most active first.
func (s *Store) DecisionsByUser(ctx context.Context) ([]Decisions, error) {
	out := []Decisions{}
	if s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT approved_by, count(*) FILTER (WHERE status <> 'rejected'), count(*) FILTER (WHERE status = 'rejected'), max(executed_at)
		   FROM remediations
		  WHERE approved_by IS NOT NULL AND created_at > now() - interval '30 days'
		  GROUP BY approved_by ORDER BY count(*) DESC, approved_by LIMIT $1`, maxDeciders)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d Decisions
		if err := rows.Scan(&d.User, &d.Approved, &d.Rejected, &d.LastApproval); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
