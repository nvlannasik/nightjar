package incidents

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

const (
	// minOverlap: distinct stemmed terms an old root cause must share with the alert before it is
	// worth showing. 1 is noise (every Kubernetes alert shares some word with every other).
	minOverlap         = 2
	maxTerms           = 24 // ORing more than this into one tsquery buys nothing but planner work
	minTermLen         = 4
	defaultRecallLimit = 3
)

// envelopeWords is the vocabulary every alert carries: it can only manufacture overlap. Words that
// name a failure (oom, evicted, throttled, timeout) are deliberately absent: those are signal.
var envelopeWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`alert alerts alertname alertmanager firing resolved severity warning
		critical info namespace cluster kubernetes kubelet container containers instance endpoint service
		deployment prometheus grafana label labels annotation annotations summary description runbook
		dashboard source value https http true false null none automated investigation incident webhook`) {
		m[w] = true
	}
	return m
}()

var (
	camelLower = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	camelAcro  = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)
	nonAlnum   = regexp.MustCompile(`[^a-z0-9]+`)
	allDigits  = regexp.MustCompile(`^\d+$`)
)

// queryTerms is the terms fed to the similarity tier. CamelCase is split first: `KubePodCrashLooping`
// is one token to a tokenizer and matches nothing, but crash/looping match plenty.
func queryTerms(text string) []string {
	text = camelLower.ReplaceAllString(text, "${1} ${2}")
	text = camelAcro.ReplaceAllString(text, "${1} ${2}")
	// JS lower-cases İ to i + U+0307 (which then splits the word); Go's ToLower gives a bare i.
	text = strings.ToLower(strings.ReplaceAll(text, "İ", "i̇"))
	var out []string
	seen := map[string]bool{}
	for _, w := range nonAlnum.Split(text, -1) {
		if len(w) < minTermLen || len(w) > 32 || allDigits.MatchString(w) || envelopeWords[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
		if len(out) == maxTerms {
			break
		}
	}
	return out
}

type hypoRow struct {
	CreatedAt                                          time.Time
	Severity, Assessed, Confidence, RootCause, Cluster *string
}

type confRow struct {
	CreatedAt                           time.Time
	Confirmed, Action, Outcome, Cluster *string
}

type similarRow struct {
	CreatedAt            time.Time
	Alertname            string
	Namespace, RootCause *string
	Overlap              int
}

// RecallOpts: Scope is the multi-cluster recall (the same cluster's rows keep their tiers; another
// cluster's drop to "possibly related", labelled); nil is single-cluster recall, unchanged.
type RecallOpts struct {
	QueryText string
	Limit     int // 0 = 3
	Scope     *Scope
}

// RecallIncidents is DevOpsAgent.recallIncidents: recall keyed by the alert's own cluster.
func (s *Store) RecallIncidents(ctx context.Context, labels map[string]string, queryText string) (string, error) {
	return s.RecallForAlert(ctx, labels, RecallOpts{QueryText: queryText, Scope: ScopeFor(labels, s.reg)})
}

// RecallForAlert is IncidentMemory.recall: prior knowledge for the same alert (+ namespace when
// present), in trust tiers that must never be flattened: human-CONFIRMED feedback, the agent's own
// hypotheses for the same alert, and, only with QueryText, incidents whose recorded root cause merely
// shares vocabulary (weakest: a lead, not an answer).
func (s *Store) RecallForAlert(ctx context.Context, labels map[string]string, o RecallOpts) (string, error) {
	alertname := labels["alertname"]
	if s.pool == nil || alertname == "" {
		return "", nil
	}
	ns := nsParam(labels)
	limit := o.Limit
	if limit == 0 {
		limit = defaultRecallLimit
	}
	fetch := limit
	var local *string
	if o.Scope != nil {
		local = o.Scope.Local
		if o.Scope.Cluster != nil {
			fetch = limit * 2
		}
	}
	hypo, err := s.hypoRows(ctx, alertname, ns, fetch, local)
	if err != nil {
		return "", err
	}
	conf, err := s.confirmedRows(ctx, alertname, ns, fetch, local)
	if err != nil {
		return "", err
	}
	var sim []similarRow
	if o.QueryText != "" {
		sim = s.similarRows(ctx, o.QueryText, alertname, ns, limit)
	}
	return renderRecall(ns, limit, o.Scope, hypo, conf, sim), nil
}

func (s *Store) hypoRows(ctx context.Context, alertname string, ns *string, fetch int, local *string) ([]hypoRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT created_at, severity, assessed_severity, confidence, root_cause, COALESCE(cluster, $4::text) AS cluster
           FROM incidents
          WHERE alertname = $1 AND ($2::text IS NULL OR namespace = $2) AND `+topLevel+`
          ORDER BY created_at DESC
          LIMIT $3`, alertname, ns, fetch, local)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []hypoRow
	for rows.Next() {
		var r hypoRow
		if err := rows.Scan(&r.CreatedAt, &r.Severity, &r.Assessed, &r.Confidence, &r.RootCause, &r.Cluster); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) confirmedRows(ctx context.Context, alertname string, ns *string, fetch int, local *string) ([]confRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT f.created_at, f.confirmed_root_cause, f.action_taken, f.outcome, COALESCE(i.cluster, $4::text) AS cluster
           FROM incident_feedback f
           JOIN incidents i ON i.id = f.incident_id
          WHERE i.alertname = $1 AND ($2::text IS NULL OR i.namespace = $2)
          ORDER BY f.created_at DESC
          LIMIT $3`, alertname, ns, fetch, local)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []confRow
	for rows.Next() {
		var r confRow
		if err := rows.Scan(&r.CreatedAt, &r.Confirmed, &r.Action, &r.Outcome, &r.Cluster); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// similarRows is the weakest tier: incidents whose root_cause shares at least minOverlap distinct
// stemmed terms with the alert text. The GIN index on root_cause_tsv does the cheap filtering (@@);
// the overlap count ranks and thresholds the survivors (ts_rank on an OR query scores a two-term hit
// like a one-term hit). Rows the exact-match tiers cover are excluded. A failure is logged and
// swallowed: the other tiers stand on their own.
func (s *Store) similarRows(ctx context.Context, queryText, alertname string, ns *string, limit int) []similarRow {
	terms := queryTerms(queryText)
	if len(terms) < minOverlap {
		return nil // can't clear the bar: don't bother the DB
	}
	rows, err := s.pool.Query(ctx,
		`WITH q AS (
           SELECT to_tsquery('english', array_to_string($1::text[], ' | ')) AS tsq,
                  (SELECT array_agg(DISTINCT lexeme)
                     FROM unnest(to_tsvector('english', array_to_string($1::text[], ' ')))) AS lex
         ),
         cand AS (
           SELECT i.created_at, i.alertname, i.namespace, i.root_cause,
                  (SELECT count(*) FROM unnest(i.root_cause_tsv) u WHERE u.lexeme = ANY(q.lex))::int AS overlap
             FROM incidents i, q
            WHERE i.root_cause_tsv @@ q.tsq
              AND NOT (i.alertname = $2 AND ($3::text IS NULL OR i.namespace = $3))
              AND i.parent_id IS NULL AND i.rca NOT LIKE 'Merged into%'
         )
         SELECT * FROM cand WHERE overlap >= $4 ORDER BY overlap DESC, created_at DESC LIMIT $5`,
		terms, alertname, ns, minOverlap, limit)
	if err != nil {
		logger.FromContext(ctx).Warn("incidents: recallSimilar failed", "err", err)
		return nil
	}
	defer rows.Close()
	var out []similarRow
	for rows.Next() {
		var r similarRow
		if err := rows.Scan(&r.CreatedAt, &r.Alertname, &r.Namespace, &r.RootCause, &r.Overlap); err != nil {
			logger.FromContext(ctx).Warn("incidents: recallSimilar failed", "err", err)
			return nil
		}
		out = append(out, r)
	}
	if rows.Err() != nil {
		logger.FromContext(ctx).Warn("incidents: recallSimilar failed", "err", rows.Err())
		return nil
	}
	return out
}

func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

// cut300 is `String(s).slice(0, 300)`.
func cut300(s string) string { return jsstr.Cut16(s, 300) }

// orStr is JS `v || fallback` for a nullable string.
func orStr(p *string, fallback string) string {
	if p == nil || *p == "" {
		return fallback
	}
	return *p
}

// jsNull prints a nullable cluster the way a JS template literal does.
func jsNull(p *string) string {
	if p == nil {
		return "null"
	}
	return *p
}

func eqCluster(p *string, want *string) bool {
	return p != nil && want != nil && *p == *want
}

// split divides rows into the scope cluster's own and the rest; unkeyed, everything is "own".
func split[T any](rows []T, cl func(T) *string, scope *Scope) (own, other []T) {
	for _, r := range rows {
		if scope == nil || scope.Cluster == nil || eqCluster(cl(r), scope.Cluster) {
			own = append(own, r)
		} else {
			other = append(other, r)
		}
	}
	return own, other
}

// elsewhereLines are the other clusters' confirmed causes, then their own RCAs, cut to limit.
func elsewhereLines(conf []confRow, hypo []hypoRow, limit int) []string {
	var out []string
	for _, r := range conf {
		what := r.Confirmed
		if what == nil {
			what = r.Action
		}
		out = append(out, fmt.Sprintf("- %s — confirmed on %s: %s (outcome: %s)", day(r.CreatedAt), jsNull(r.Cluster), cut300(str(what)), orStr(r.Outcome, "unknown")))
	}
	for _, r := range hypo {
		out = append(out, fmt.Sprintf("- %s — seen on %s (the agent's own RCA, confidence %s): %s", day(r.CreatedAt), jsNull(r.Cluster), orStr(r.Confidence, "?"), cut300(str(r.RootCause))))
	}
	return out[:min(limit, len(out))]
}

// renderRecall is the text that goes into the investigation's input: it equals the TS recall() output
// for the same rows (see testdata/recall_*.golden). hypoAll/confAll hold up to twice the limit when
// the scope is keyed; the same cluster's rows are the first tiers, the rest "possibly related".
func renderRecall(ns *string, limit int, scope *Scope, hypoAll []hypoRow, confAll []confRow, similar []similarRow) string {
	hypo, hypoElse := split(hypoAll, func(r hypoRow) *string { return r.Cluster }, scope)
	conf, confElse := split(confAll, func(r confRow) *string { return r.Cluster }, scope)
	hypo, conf = hypo[:min(limit, len(hypo))], conf[:min(limit, len(conf))]
	where := ""
	if ns != nil && *ns != "" {
		where = " in namespace " + *ns
	}
	var sections []string
	if len(conf) > 0 {
		sections = append(sections, confirmedSection(where, conf))
	}
	if len(hypo) > 0 {
		sections = append(sections, hypoSection(where, hypo))
	}
	if lines := elsewhereLines(confElse, hypoElse, limit); len(lines) > 0 {
		sections = append(sections, strings.Join(append(append([]string{"## Possibly related — same alert on another cluster"}, lines...),
			"Same alert name, different cluster: a lead worth checking, not a prior. A cause confirmed there was confirmed for THAT cluster's workloads, which may differ from this one's."), "\n"))
	}
	if len(similar) > 0 {
		sections = append(sections, similarSection(similar))
	}
	return strings.Join(sections, "\n\n")
}

func confirmedSection(where string, conf []confRow) string {
	lines := []string{"## Previously CONFIRMED by on-call — same alert" + where}
	for _, r := range conf {
		var parts []string
		if c := str(r.Confirmed); c != "" {
			parts = append(parts, "root cause: "+cut300(c))
		}
		if a := str(r.Action); a != "" {
			parts = append(parts, "action: "+cut300(a))
		}
		parts = append(parts, "outcome: "+orStr(r.Outcome, "unknown"))
		lines = append(lines, "- "+day(r.CreatedAt)+" — "+strings.Join(parts, "; "))
	}
	return strings.Join(append(lines,
		"These were confirmed by a human. Treat them as a strong prior, but verify the current state still matches before reusing.",
		"If fresh evidence confirms this is the same issue again, reply concisely: known recurrence + confirmed root cause + the evidence you verified + the concrete recommended fix (exact identifiers). No full RCA template needed."), "\n")
}

func hypoSection(where string, hypo []hypoRow) string {
	lines := []string{"## Prior similar incidents — same alert" + where}
	for _, r := range hypo {
		cause := orStr(r.RootCause, "")
		cause = orStr(nilIfEmpty(cut300(cause)), "(no root cause recorded)")
		// both levels, labelled: "alert critical / assessed low" is a recurring false alarm and
		// "alert warning / assessed critical" is an under-graded alert
		alerted := "alert severity unknown"
		if s := str(r.Severity); s != "" {
			alerted = "alert " + s
		}
		assessed := "not assessed"
		if a := str(r.Assessed); a != "" {
			assessed = "assessed " + a
		}
		lines = append(lines, fmt.Sprintf("- %s (%s, %s, confidence %s): %s", day(r.CreatedAt), alerted, assessed, orStr(r.Confidence, "?"), cause))
	}
	return strings.Join(append(lines,
		"These are hypotheses from earlier investigations, NOT ground truth. Confirm with fresh evidence before reusing a root cause."), "\n")
}

func similarSection(similar []similarRow) string {
	lines := []string{"## Possibly related — matched on wording, not on alert identity"}
	for _, r := range similar {
		at := r.Alertname
		if n := str(r.Namespace); n != "" {
			at += " in " + n
		}
		lines = append(lines, fmt.Sprintf("- %s — %s (%d shared terms): %s", day(r.CreatedAt), at, r.Overlap, cut300(str(r.RootCause))))
	}
	return strings.Join(append(lines,
		"These surfaced because their recorded root cause shares vocabulary with this alert — a lexical overlap, NOT a causal link, and a different alert entirely. Weakest tier: treat each as one lead worth checking, never as an explanation. Cite one only if your own evidence independently supports it."), "\n")
}
