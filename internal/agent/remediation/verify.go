package remediation

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Post-remediation verification (schema: migrations/006). The question is "did the problem go away",
// not "what do the pods look like now": the alert that paged is the primary signal, pod health the
// corroborating detail, and the answer is a verdict with the evidence it was read from. Everything in
// this file is pure, so the decision table is testable without a cluster.

// Verdict is what a check concluded.
type Verdict string

// The four verdicts.
const (
	Recovered    Verdict = "recovered"
	Unchanged    Verdict = "unchanged"
	Worse        Verdict = "worse"
	Inconclusive Verdict = "inconclusive"
)

// AlertStatus is what Alertmanager says about the alert that paged. "none" = no alert behind this
// remediation (mention-driven); "unknown" = Alertmanager was asked and could not be read. Collapsing
// the two would let a broken tool call read as "there is no alert", i.e. as success.
type AlertStatus string

// The AlertState answers.
const (
	AlertFiring  AlertStatus = "firing"
	AlertCleared AlertStatus = "cleared"
	AlertUnknown AlertStatus = "unknown"
	AlertNone    AlertStatus = "none"
)

// Target is the remediated workload; Kind is set only on a GitOps check.
type Target struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Kind      string `json:"kind,omitempty"`
}

// AlertState: is the alert that paged us still active? Asked of Alertmanager, not Prometheus: it is
// the fan-in point for every evaluator, so a log-based alert is visible here and invisible to
// `/api/v1/alerts`. Every status Alertmanager hands back means STILL FIRING (`silenced` most of all: a
// human muted the notification, not the problem); it drops resolved alerts, so presence is the signal
// and absence the recovery. A record naming another namespace or cluster is not evidence for this one,
// but a record without the label still counts. Empty alertname/namespace/cluster = unset.
func AlertState(raw, alertname, namespace, cluster string) AlertStatus {
	if alertname == "" {
		return AlertNone
	}
	var parsed any
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return AlertUnknown
	}
	groups, ok := obj(parsed)["groups"].([]any)
	if !ok {
		return AlertUnknown
	}
	for _, g := range groups {
		list, _ := obj(g)["alerts"].([]any)
		for _, r := range list {
			if holds(obj(r), alertname, namespace, cluster) {
				return AlertFiring
			}
		}
	}
	return AlertCleared
}

func holds(rec map[string]any, alertname, namespace, cluster string) bool {
	if rec["name"] != alertname {
		return false
	}
	labels := obj(rec["labels"])
	if ns, isStr := labels["namespace"].(string); namespace != "" && isStr && ns != namespace {
		return false
	}
	if rc, isStr := labels["cluster"].(string); cluster != "" && isStr && rc != cluster {
		return false
	}
	return true
}

func podLine(after *gitops.PodHealth) string {
	if after == nil {
		return "pod state unreadable"
	}
	return fmt.Sprintf("%d/%d pods ready, %s restart(s)", after.Ready, after.Total, jsstr.NumberString(after.Restarts))
}

// DecideVerdict is the decision table. `before` is the pod snapshot taken at approval time, so "worse"
// means the workload regressed WHILE we waited: readiness falling, and only that. A rollout replaces
// the pod set, so a restart delta compares different pods; restart counts stay in the detail as
// evidence, not as a trigger. alertname is "" for a remediation with no alert.
func DecideVerdict(alert AlertStatus, before, after *gitops.PodHealth, alertname string) (Verdict, string) {
	var parts []string
	switch alert {
	case AlertFiring:
		parts = append(parts, "`"+alertname+"` is still firing")
	case AlertCleared:
		parts = append(parts, "`"+alertname+"` is no longer firing")
	case AlertUnknown:
		parts = append(parts, "could not read alert state from Alertmanager")
	}
	parts = append(parts, podLine(after))
	if before != nil && after != nil && after.NotReady > before.NotReady {
		parts = append(parts, fmt.Sprintf("readiness regressed since the remediation: not-ready %d→%d", before.NotReady, after.NotReady))
		return Worse, strings.Join(parts, "; ")
	}
	return decide(alert, after), strings.Join(parts, "; ")
}

func decide(alert AlertStatus, after *gitops.PodHealth) Verdict {
	switch {
	case alert == AlertFiring:
		return Unchanged
	case alert == AlertUnknown || after == nil:
		return Inconclusive
	case alert == AlertCleared:
		// The alert going quiet while pods are still down usually means the rule stopped matching
		// (pods deleted, series gone), not that anything got better.
		if after.NotReady > 0 {
			return Inconclusive
		}
		return Recovered
	case after.Total == 0: // alert "none": pods are the only evidence there is
		return Inconclusive
	case after.NotReady == 0:
		return Recovered
	}
	return Unchanged
}

var verdictHeading = map[Verdict]string{
	Recovered:    "✅ *Verified — recovered*",
	Unchanged:    "⚠️ *Verified — not fixed*",
	Worse:        "🔴 *Verified — worse after remediation*",
	Inconclusive: "❔ *Could not verify*",
}

var verdictFooter = map[Verdict]string{
	Unchanged:    "This action did not resolve the alert — it is recorded so the same fix isn't proposed again unchanged.",
	Worse:        "The workload is in a worse state than right after the remediation. Human review recommended.",
	Inconclusive: "Treat this as no evidence either way, not as success.",
}

// VerdictMessage is the thread message. It says how long it waited, measured from when the check was
// scheduled rather than from the configured delay: a retried check waited longer than the setting says.
func VerdictMessage(c Check, v Verdict, detail string) string {
	return verdictMessageAt(c, v, detail, time.Now())
}

func verdictMessageAt(c Check, v Verdict, detail string, now time.Time) string {
	where := "`" + c.Target.Namespace + "/" + c.Target.Name + "`"
	footer := ""
	if f := verdictFooter[v]; f != "" {
		footer = "\n" + f
	}
	return verdictHeading[v] + " · " + where + ", " + waitedLabel(c.CreatedAt, now) + " after the remediation\n" + detail + "." + footer
}

// waitedLabel: a zero time is an unusable timestamp, which reads "shortly" rather than a bogus number.
func waitedLabel(createdAt, now time.Time) string {
	if createdAt.IsZero() {
		return "shortly"
	}
	ms := float64(now.UnixMilli() - createdAt.UnixMilli())
	if ms < 0 {
		return "shortly"
	}
	if minutes := math.Floor(ms/60000 + 0.5); minutes >= 1 {
		return jsstr.NumberString(minutes) + "m"
	}
	return jsstr.NumberString(math.Max(1, math.Floor(ms/1000+0.5))) + "s"
}
