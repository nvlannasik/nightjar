package incidents

import "time"

// ApprovalWindow is how long a proposed remediation can still be approved, as the interval literal the
// statements splice in. The remediation package claims and expires by the same constant.
const ApprovalWindow = "15 minutes"

// The states the list filters on. needs_you is a stage, not a column: see progressSQL.
const (
	StateOpen     = "open"
	StateResolved = "resolved"
	StateNeedsYou = "needs_you"
)

// Progress is how far an incident is: a stage of the spec's table, and the time it waits for, when it waits.
type Progress struct {
	Stage string
	Until *time.Time
}

// progressSQL is the one expression that computes the stage; List and Detail both select it, and the list's
// needs_you filter reads it too. It is two joins on the incidents table and a pair of columns:
//
//	lr  the incident's LAST remediation (created_at, then id) with its check
//	ps  the stage, from lr, the parent, resolved_at and the feedback
//
// An incident has at most one remediation in proposed/approved/executing, so the last one is the live one.
const (
	progressJoin = `LEFT JOIN LATERAL (
        SELECT r.status AS rs, r.created_at + interval '` + ApprovalWindow + `' AS win, rc.status AS cs, rc.verdict AS vd, rc.due_at AS due
          FROM remediations r LEFT JOIN remediation_checks rc ON rc.remediation_id = r.id
         WHERE r.incident_id = incidents.id ORDER BY r.created_at DESC, r.id DESC LIMIT 1) lr ON true
  CROSS JOIN LATERAL (SELECT CASE
    WHEN incidents.parent_id IS NOT NULL THEN 'merged'
    WHEN incidents.resolved_at IS NULL THEN CASE
      WHEN lr.rs = 'proposed' AND lr.win > now() THEN 'needs_you'
      WHEN lr.rs IN ('approved', 'executing') THEN 'applying'
      WHEN lr.rs = 'failed' OR lr.vd IN ('unchanged', 'worse') THEN 'not_held'
      WHEN lr.vd = 'recovered' THEN 'held'
      WHEN lr.rs = 'succeeded' AND lr.cs IN ('pending', 'running', 'awaiting') THEN 'checking'
      ELSE 'no_fix' END
    WHEN EXISTS (SELECT 1 FROM remediations r JOIN remediation_checks rc ON rc.remediation_id = r.id
                  WHERE r.incident_id = incidents.id AND rc.verdict = 'recovered') THEN 'fixed_by_agent'
    WHEN EXISTS (SELECT 1 FROM incident_feedback f WHERE f.incident_id = incidents.id AND f.outcome = 'resolved'
                    AND btrim(coalesce(f.action_taken, '')) <> '') THEN 'fixed_by_person'
    WHEN EXISTS (SELECT 1 FROM remediations r WHERE r.incident_id = incidents.id AND r.status = 'succeeded') THEN 'after_fix'
    ELSE 'cleared' END AS stage) ps`
	// progressCols is the stage and the time it waits for: the window's end, or the check's due time (none while
	// a pull request waits to be merged).
	progressCols = `ps.stage, CASE ps.stage WHEN 'needs_you' THEN lr.win WHEN 'checking' THEN CASE WHEN lr.cs <> 'awaiting' THEN lr.due END END`
)
