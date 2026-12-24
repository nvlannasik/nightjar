// Package postmortem drafts an incident postmortem (TS agent/postmortem, spec
// 2026-10-14-postmortem-draft-design): the facts (timeline, durations, numbers) are assembled from
// data by code, the model writes only the narrative under six headings, and the Slack card is
// code-built too. The model never writes a fact, and a source that could not be read is listed
// under Sources, never silently dropped.
package postmortem

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Timestamps are ISO strings (JS toISOString, millisecond precision) and "" is null: a NULL column
// and an absent value read the same everywhere below. A *string is where TS's `?? "x"` tells null
// from "".

// Incident is the incident row.
type Incident struct {
	ID               int64   `json:"id"`
	Alertname        string  `json:"alertname"`
	Namespace        *string `json:"namespace"`
	Severity         *string `json:"severity"`
	AssessedSeverity *string `json:"assessedSeverity"`
	AlertStartedAt   string  `json:"alertStartedAt"`
	CreatedAt        string  `json:"createdAt"`
	ResolvedAt       string  `json:"resolvedAt"`
	ResolvedBy       string  `json:"resolvedBy"`
	RootCause        *string `json:"rootCause"`
	RCA              string  `json:"rca"`
}

// Remediation is one remediation with its verification verdict.
type Remediation struct {
	Action     string  `json:"action"`
	Summary    string  `json:"summary"`
	Status     string  `json:"status"`
	ApprovedBy *string `json:"approvedBy"`
	CreatedAt  string  `json:"createdAt"`
	ExecutedAt string  `json:"executedAt"`
	Verdict    *string `json:"verdict"`
	Result     string  `json:"result"`
}

// Related is an alert merged into the incident.
type Related struct {
	ID         int64    `json:"id"`
	Alertname  string   `json:"alertname"`
	Subjects   []string `json:"subjects"`
	CreatedAt  string   `json:"createdAt"`
	ResolvedAt string   `json:"resolvedAt"`
}

// Confirmed is a human-confirmed feedback row.
type Confirmed struct {
	By        *string `json:"by"`
	RootCause *string `json:"rootCause"`
	Action    *string `json:"action"`
	Outcome   *string `json:"outcome"`
	At        string  `json:"at"`
}

// Investigation is the first investigate run's start and end on the incident's own thread.
type Investigation struct {
	StartedAt string `json:"startedAt"`
	EndedAt   string `json:"endedAt"`
}

// Facts is everything a draft is built from.
type Facts struct {
	Incident      Incident                `json:"incident"`
	Changes       *changes.ChangeTimeline `json:"changes"`
	Remediations  []Remediation           `json:"remediations"`
	Related       []Related               `json:"related"`
	Confirmed     []Confirmed             `json:"confirmed"`
	Humans        []string                `json:"humans"`
	Investigation *Investigation          `json:"investigation"`
	Unavailable   []string                `json:"unavailable"`
}

// TimelineEvent is one row of the Timeline table.
type TimelineEvent struct {
	At    string `json:"at"`
	Event string `json:"event"`
}

func alertAt(f Facts) string {
	if f.Incident.AlertStartedAt != "" {
		return f.Incident.AlertStartedAt
	}
	return f.Incident.CreatedAt
}

// resolvedEvent: `resolved_by` is who flipped the status, not what fixed the fault. A bare
// "resolved by reconciler" read to the model (live, incident 267) as the system healing itself.
func resolvedEvent(by string) string {
	switch by {
	case "reconciler":
		return "marked resolved by the agent's reconciler (the alert stopped firing)"
	case "alertmanager":
		return "resolved (Alertmanager reported the alert cleared)"
	case "":
		return "resolved"
	}
	return "marked resolved by " + by
}

// approver is who approved, as the facts say it: a Slack id as it is, a dashboard account by its name.
func approver(s *string) string {
	if s != nil {
		if name, ok := remediation.DashboardName(*s); ok {
			return name + ", on the dashboard"
		}
	}
	return orQ(s)
}

func orQ(s *string) string {
	if s == nil {
		return "?"
	}
	return *s
}

func remediationEvents(r Remediation) []TimelineEvent {
	ev := []TimelineEvent{{r.CreatedAt, "proposed: " + r.Summary}}
	if r.ExecutedAt == "" {
		return ev
	}
	pr := ""
	if strings.HasPrefix(r.Result, "https://") {
		pr = " · PR " + r.Result
	}
	verdict := "pending"
	if r.Verdict != nil {
		verdict = *r.Verdict
	}
	return append(ev, TimelineEvent{r.ExecutedAt, fmt.Sprintf("executed (approved by %s) · %s · verdict %s%s", approver(r.ApprovedBy), r.Status, verdict, pr)})
}

// parseAt is Date.parse for the ISO strings this package holds; ok=false is NaN.
func parseAt(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

// TimelineOf is every source's events in ascending time, stable on ties.
func TimelineOf(f Facts) []TimelineEvent {
	// A createdAt fallback is the agent noticing the incident, not Alertmanager's own alertStartedAt:
	// saying "alert fired" for it invents a start time the data never gave us.
	first := "incident recorded"
	if f.Incident.AlertStartedAt != "" {
		first = "alert fired"
	}
	ev := []TimelineEvent{{alertAt(f), first}}
	if f.Changes != nil {
		for _, c := range f.Changes.Changes {
			base := c.Workload + " " + c.Kind
			if c.Revision != "" {
				base += " rev " + c.Revision
			}
			if len(c.Diff) > 0 {
				d := c.Diff[0]
				base += ": " + d.Field + " " + d.From + " → " + d.To
			}
			ev = append(ev, TimelineEvent{c.At, base})
		}
		for _, c := range f.Changes.Commits {
			ev = append(ev, TimelineEvent{c.At, fmt.Sprintf("commit %s \"%s\" by %s", jsstr.Cut16(c.SHA, 7), c.Message, c.Author)})
		}
	}
	if f.Investigation != nil && f.Investigation.StartedAt != "" {
		ev = append(ev, TimelineEvent{f.Investigation.StartedAt, "investigation started"})
	}
	if f.Investigation != nil && f.Investigation.EndedAt != "" {
		ev = append(ev, TimelineEvent{f.Investigation.EndedAt, "RCA posted"})
	}
	for _, r := range f.Related {
		ev = append(ev, TimelineEvent{r.CreatedAt, fmt.Sprintf("related alert %s on %s joined", r.Alertname, strings.Join(r.Subjects, ", "))})
	}
	for _, r := range f.Remediations {
		ev = append(ev, remediationEvents(r)...)
	}
	if f.Incident.ResolvedAt != "" {
		ev = append(ev, TimelineEvent{f.Incident.ResolvedAt, resolvedEvent(f.Incident.ResolvedBy)})
	}
	// An unparseable time compares equal (JS: a NaN comparator result counts as 0).
	sort.SliceStable(ev, func(i, j int) bool {
		a, ok1 := parseAt(ev[i].At)
		b, ok2 := parseAt(ev[j].At)
		return ok1 && ok2 && a.Before(b)
	})
	return ev
}

// Numbers are the measured durations (nil is unknown) and counts.
type Numbers struct {
	TimeToRcaMs, TimeToMitigationMs, DurationMs *int64
	RelatedAlerts, Remediations                 int
}

// NumbersOf: every duration is measured FROM the alert firing. Without a real AlertStartedAt the
// only "start" is createdAt (when the agent noticed, not when the problem began), so a duration
// from it would be a guess dressed as a measurement: nil, not a number.
func NumbersOf(f Facts) Numbers {
	n := Numbers{RelatedAlerts: len(f.Related), Remediations: len(f.Remediations)}
	if f.Incident.AlertStartedAt == "" {
		return n
	}
	start, ok := parseAt(f.Incident.AlertStartedAt)
	if !ok {
		return n
	}
	since := func(at string) *int64 {
		t, ok := parseAt(at)
		if !ok || at == "" {
			return nil
		}
		ms := t.Sub(start).Milliseconds()
		return &ms
	}
	if f.Investigation != nil {
		n.TimeToRcaMs = since(f.Investigation.EndedAt)
	}
	for _, r := range f.Remediations {
		if r.Verdict == nil || *r.Verdict != "recovered" || r.ExecutedAt == "" {
			continue
		}
		if ms := since(r.ExecutedAt); ms != nil && (n.TimeToMitigationMs == nil || *ms < *n.TimeToMitigationMs) {
			n.TimeToMitigationMs = ms
		}
	}
	n.DurationMs = since(f.Incident.ResolvedAt)
	return n
}

func fmtTime(iso string) string {
	return strings.Replace(jsstr.Cut16(iso, 16), "T", " ", 1)
}

func escCell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", `\|`), "\n", " ")
}

func fmtMs(ms *int64) string {
	if ms == nil {
		return "—"
	}
	return blocks.FormatDuration(float64(*ms))
}

// RenderFacts is the one source of the Timeline and Numbers sections: the model never writes either.
func RenderFacts(f Facts) string {
	rows := make([]string, 0, 8)
	for _, e := range TimelineOf(f) {
		rows = append(rows, "| "+fmtTime(e.At)+" | "+escCell(e.Event)+" |")
	}
	n := NumbersOf(f)
	numbers := strings.Join([]string{
		"- Time to RCA: " + fmtMs(n.TimeToRcaMs),
		"- Time to mitigation: " + fmtMs(n.TimeToMitigationMs),
		"- Duration: " + fmtMs(n.DurationMs),
		fmt.Sprintf("- Related alerts: %d", n.RelatedAlerts),
		fmt.Sprintf("- Remediations: %d", n.Remediations),
	}, "\n")
	return "## Timeline\n\n| Time (UTC) | Event |\n|---|---|\n" + strings.Join(rows, "\n") + "\n\n## Numbers\n\n" + numbers
}
