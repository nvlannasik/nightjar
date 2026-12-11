package remediation

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// RecallRow is one past executed remediation of an alert.
type RecallRow struct {
	Summary, Status, Result string
	CreatedAt               time.Time
	// Verdict and Detail are the post-remediation check's; empty = never verified, which recall says out loud.
	Verdict, Detail string
}

// RecallForAlert is the agent's memory: past executed remediations for the same alert (joined via the
// incident), so a recurring incident recalls what was actually done. `succeeded` only means the call
// returned cleanly; the verdict says whether the alert went away, and a succeeded + unchanged pair is
// the negative prior. The join is 1:1 (one_check_per_remediation). scope: dev and stg share alertnames,
// so a multi-cluster recall surfaces only the SAME cluster's rows (NULL reads as local); nil = no
// cluster predicate. Errors are logged and read as no rows.
func (s *Store) RecallForAlert(ctx context.Context, alertname string, namespace *string, limit int, scope *incidents.Scope) []RecallRow {
	if s.pool == nil {
		return nil
	}
	sql := `SELECT r.params->>'summary' AS summary, r.status, r.result, r.created_at,
                c.verdict, c.detail
           FROM remediations r
           JOIN incidents i ON r.incident_id = i.id
           LEFT JOIN remediation_checks c ON c.remediation_id = r.id AND c.verdict IS NOT NULL
          WHERE i.alertname = $1 AND i.namespace IS NOT DISTINCT FROM $2
            AND r.status IN ('succeeded', 'failed')`
	args := []any{alertname, namespace, limit}
	if scope != nil {
		sql += `
            AND COALESCE(i.cluster, $4::text) IS NOT DISTINCT FROM $5::text`
		args = append(args, scope.Local, scope.Cluster)
	}
	rows, err := s.pool.Query(ctx, sql+`
          ORDER BY r.created_at DESC LIMIT $3`, args...)
	if err != nil {
		slog.Error("[remediation] recallForAlert failed", "error", err)
		return nil
	}
	defer rows.Close()
	var out []RecallRow
	for rows.Next() {
		var r RecallRow
		var summary, result, verdict, detail *string
		if err := rows.Scan(&summary, &r.Status, &result, &r.CreatedAt, &verdict, &detail); err != nil {
			slog.Error("[remediation] recallForAlert failed", "error", err)
			return nil
		}
		r.Summary, r.Result, r.Verdict, r.Detail = "(remediation)", deref(result), deref(verdict), deref(detail)
		if summary != nil {
			r.Summary = *summary
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		slog.Error("[remediation] recallForAlert failed", "error", err)
		return nil
	}
	return out
}

// Recall is what the investigation reads about earlier remediations of this alert ("" = none, and for a
// mention-driven flow with no alertname). scope is incidents.ResolveScope(labels, registry). It fits
// intake.WorkerDeps.Remediations through a closure over the store and the registry.
func Recall(ctx context.Context, s *Store, labels map[string]string, scope *incidents.Scope) string {
	alertname := labels["alertname"]
	if alertname == "" {
		return ""
	}
	var ns *string
	if v, ok := labels["namespace"]; ok {
		ns = &v
	}
	return renderRecall(labels, s.RecallForAlert(ctx, alertname, ns, 3, scope))
}

func renderRecall(labels map[string]string, rows []RecallRow) string {
	if len(rows) == 0 {
		return ""
	}
	heading := "## Previously remediated — same alert"
	if ns := labels["namespace"]; ns != "" {
		heading += " in namespace " + ns
	}
	out := []string{heading}
	failed := false
	for _, r := range rows {
		pr := ""
		if strings.HasPrefix(r.Result, "http") {
			pr = " (PR: " + r.Result + ")"
		}
		// The verdict says whether it WORKED; an unverified row says so rather than reading as a silent success.
		verdict := " → never verified"
		if r.Verdict != "" {
			verdict = " → verified " + r.Verdict
			if r.Detail != "" {
				verdict += " (" + r.Detail + ")"
			}
		}
		out = append(out, "- "+jsstr.ISOString(r.CreatedAt)[:10]+": "+r.Summary+" — "+r.Status+pr+verdict)
		failed = failed || r.Verdict == "unchanged" || r.Verdict == "worse"
	}
	out = append(out, "These are prior actions taken for this recurring issue. Prefer confirming whether the same fix still applies over proposing a brand-new one.")
	if failed {
		out = append(out, `A "verified unchanged" or "verified worse" entry is evidence the action did NOT fix this alert — the agent already ran it and re-checked afterwards. Do not propose that same action again unless you can state what is different this time; if the same fix keeps not holding, the root cause is upstream of it, and that is what to investigate.`)
	}
	return strings.Join(out, "\n")
}
