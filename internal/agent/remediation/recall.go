package remediation

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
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
	rows, err := s.recallRows(ctx, alertname, namespace, limit, scope)
	if err != nil {
		slog.Error("[remediation] recallForAlert failed", "error", err)
		return nil
	}
	return rows
}

// recallRows is RecallForAlert with its failure kept.
func (s *Store) recallRows(ctx context.Context, alertname string, namespace *string, limit int, scope *incidents.Scope) ([]RecallRow, error) {
	if s.pool == nil {
		return nil, nil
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
		return nil, err
	}
	defer rows.Close()
	var out []RecallRow
	for rows.Next() {
		var r RecallRow
		var summary, result, verdict, detail *string
		if err := rows.Scan(&summary, &r.Status, &result, &r.CreatedAt, &verdict, &detail); err != nil {
			return nil, err
		}
		r.Summary, r.Result, r.Verdict, r.Detail = "(remediation)", deref(result), deref(verdict), deref(detail)
		if summary != nil {
			r.Summary = *summary
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Recall is what the investigation reads about earlier remediations of this alert ("" = none, and for a
// mention-driven flow with no alertname). scope is incidents.ResolveScope(labels, registry). It fits
// intake.WorkerDeps.Remediations through a closure over the store and the registry.
func Recall(ctx context.Context, s *Store, labels map[string]string, scope *incidents.Scope) string {
	alertname, ns := recallKey(labels)
	if alertname == "" {
		return ""
	}
	return renderRecall(labels, s.RecallForAlert(ctx, alertname, ns, 3, scope))
}

// RecallChecked is Recall for the dashboard, which must tell "nothing recalled" from "could not read it":
// the same text, and the read's failure instead of an empty string.
func RecallChecked(ctx context.Context, s *Store, labels map[string]string, scope *incidents.Scope) (string, error) {
	alertname, ns := recallKey(labels)
	if alertname == "" {
		return "", nil
	}
	rows, err := s.recallRows(ctx, alertname, ns, 3, scope)
	if err != nil {
		return "", err
	}
	return renderRecall(labels, rows), nil
}

// AlertRecall is the dashboard's "what the agent will read" for an alert's labels: the incident memory's recall
// and this one, each as the investigation reads it, under the scope the labels' cluster resolves to. The text
// the model also gets from similar wording needs the alert's own text, which a key does not have, and is not here.
func AlertRecall(inc *incidents.Store, s *Store, reg cluster.Registry) func(ctx context.Context, labels map[string]string) (string, string, error) {
	return func(ctx context.Context, labels map[string]string) (string, string, error) {
		fromIncidents, err := inc.RecallIncidents(ctx, labels, "")
		if err != nil {
			return "", "", err
		}
		fromRemediations, err := RecallChecked(ctx, s, labels, incidents.ResolveScope(labels, reg))
		return fromIncidents, fromRemediations, err
	}
}

// recallKey is the alert's name and its namespace, nil when the labels carry none.
func recallKey(labels map[string]string) (string, *string) {
	var ns *string
	if v, ok := labels["namespace"]; ok {
		ns = &v
	}
	return labels["alertname"], ns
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
