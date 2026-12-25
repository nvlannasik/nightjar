package api

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/pkg/redact"
)

var errIncidentNotFound = &apiError{http.StatusNotFound, "not_found", "no such incident", 0}

// otelTraceID is what the tracing UI's /trace/<id> takes: 32 lower-case hex digits.
var otelTraceID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// GetIncident answers one incident with everything the page shows. The reads run one after another: one
// connection of the API's small pool per request. Any one failing is a 503, never a page with a part missing.
func (h *handlers) GetIncident(ctx context.Context, req gen.GetIncidentRequestObject) (gen.GetIncidentResponseObject, error) {
	d, err := h.d.Incidents.Detail(ctx, req.Id)
	if err != nil {
		return nil, h.unavailable(ctx, "read incident", err)
	}
	if d == nil {
		return nil, errIncidentNotFound
	}
	thread := deref(d.ThreadTs)
	rems, err := h.d.Remediations.ForIncident(ctx, d.ID)
	if err != nil {
		return nil, h.unavailable(ctx, "read remediations", err)
	}
	fb, err := h.d.Incidents.FeedbackOf(ctx, d.ID)
	if err != nil {
		return nil, h.unavailable(ctx, "read feedback", err)
	}
	lines, err := h.d.Usage.ForIncident(ctx, d.ID, thread)
	if err != nil {
		return nil, h.unavailable(ctx, "read usage", err)
	}
	kids, err := h.d.Incidents.Children(ctx, d.ID)
	if err != nil {
		return nil, h.unavailable(ctx, "read children", err)
	}
	has, err := h.d.Postmortems.HasDraft(ctx, d.ID)
	if err != nil {
		return nil, h.unavailable(ctx, "read postmortem", err)
	}
	otel := ""
	if thread != "" {
		if otel, err = h.d.Trace.OtelTraceID(ctx, thread); err != nil {
			return nil, h.unavailable(ctx, "read trace id", err)
		}
	}
	names := h.d.Names.Names(ctx, slackIDs(rems, fb))
	out := gen.IncidentDetail{Id: d.ID, Alertname: d.Alertname, Namespace: d.Namespace, Cluster: d.Cluster, Severity: d.Severity,
		Confidence: d.Confidence, Headline: d.Headline, Cause: causeRef(d.Cause), CauseOthers: d.CauseOthers, CreatedAt: d.CreatedAt, FiredAt: d.AlertStartedAt, ResolvedAt: d.ResolvedAt, Progress: progress(d.Progress), Rca: d.RCA, ParentId: d.ParentID,
		TraceUrl: h.traceURL(otel), HasPostmortem: has, Changes: h.changes(ctx, d.ID, d.Changes),
		Remediations: make([]gen.Remediation, 0, len(rems)), Feedback: make([]gen.FeedbackEntry, 0, len(fb)),
		Children: make([]gen.ChildIncident, 0, len(kids)), Usage: make([]gen.TokenLine, 0, len(lines))}
	if d.Channel != nil && d.ThreadTs != nil && *d.Channel != "" && *d.ThreadTs != "" {
		out.Slack = &gen.SlackThread{Channel: *d.Channel, ThreadTs: *d.ThreadTs}
	}
	for _, r := range rems {
		out.Remediations = append(out.Remediations, remediationOf(r, names))
	}
	for _, f := range fb {
		out.Feedback = append(out.Feedback, gen.FeedbackEntry{From: person(f.SlackUser, names), ConfirmedRootCause: f.ConfirmedRootCause,
			ActionTaken: f.ActionTaken, Outcome: f.Outcome, CreatedAt: f.CreatedAt})
	}
	for _, c := range kids {
		out.Children = append(out.Children, gen.ChildIncident{Id: c.ID, Alertname: c.Alertname, Subjects: c.Subjects,
			CreatedAt: c.CreatedAt, FiredAt: c.AlertStartedAt, ResolvedAt: c.ResolvedAt})
	}
	for _, l := range lines {
		out.Usage = append(out.Usage, h.tokenLine(l))
	}
	return gen.GetIncident200JSONResponse(out), nil
}

// GetIncidentHarness answers what the harness did on the incident's thread; an incident with no thread has
// nothing recorded, which is an empty list and not an error.
func (h *handlers) GetIncidentHarness(ctx context.Context, req gen.GetIncidentHarnessRequestObject) (gen.GetIncidentHarnessResponseObject, error) {
	d, err := h.d.Incidents.Detail(ctx, req.Id)
	if err != nil {
		return nil, h.unavailable(ctx, "read incident", err)
	}
	if d == nil {
		return nil, errIncidentNotFound
	}
	items := []gen.HarnessEvent{}
	if thread := deref(d.ThreadTs); thread != "" {
		evs, err := h.d.Trace.Timeline(ctx, thread)
		if err != nil {
			return nil, h.unavailable(ctx, "read harness events", err)
		}
		for _, e := range evs {
			items = append(items, gen.HarnessEvent{Id: e.ID, Run: e.Run, Kind: e.Kind, Name: e.Name, Outcome: e.Outcome,
				Detail: e.Detail, Size: e.Size, FirstLine: e.FirstLine, Ms: e.Ms, CreatedAt: e.CreatedAt})
		}
	}
	return gen.GetIncidentHarness200JSONResponse{Items: items}, nil
}

// traceURL is the tracing UI's page for the run, only when both halves are well-formed: the id is spliced into a link.
func (h *handlers) traceURL(id string) *string {
	base := strings.TrimRight(h.d.TracingURL, "/")
	if base == "" || !otelTraceID.MatchString(id) {
		return nil
	}
	u := base + "/trace/" + id
	return &u
}

func progress(p incidents.Progress) gen.Progress {
	return gen.Progress{Stage: gen.ProgressStage(p.Stage), Until: p.Until}
}

func (h *handlers) tokenLine(l usage.Line) gen.TokenLine {
	t := gen.TokenLine{Backend: l.Backend, Model: l.Model, Calls: l.Calls, Input: l.Input, Output: l.Output,
		CacheRead: l.CacheRead, CacheCreation: l.CacheCreation}
	if p, ok := h.d.Prices[l.Backend]; ok {
		if c, ok := llm.CostUSD(&p, int(l.Input), int(l.Output), int(l.CacheRead)); ok {
			t.CostUsd = &c
		}
	}
	return t
}

// slackIDs is every Slack user id the page names: who approved (but not on the dashboard) and who gave feedback.
func slackIDs(rems []remediation.Record, fb []incidents.FeedbackRow) []string {
	var ids []string
	for _, r := range rems {
		if r.ApprovedBy != nil {
			if _, dash := remediation.DashboardName(*r.ApprovedBy); !dash {
				ids = append(ids, *r.ApprovedBy)
			}
		}
	}
	for _, f := range fb {
		if f.SlackUser != nil {
			ids = append(ids, *f.SlackUser)
		}
	}
	return ids
}

// person is the id, always, and its name when there is one.
func person(id *string, names map[string]string) *gen.Person {
	if id == nil {
		return nil
	}
	p := gen.Person{Id: *id}
	if n, ok := remediation.DashboardName(*id); ok { // an account of this dashboard: no Slack to ask
		p.Name = &n
	} else if n, ok := names[*id]; ok {
		p.Name = &n
	}
	return &p
}

func remediationOf(r remediation.Record, names map[string]string) gen.Remediation {
	out := gen.Remediation{Id: r.ID, Action: r.Action, Params: paramsOf(r.Params), HasBackup: r.HasBackup, Status: r.Status,
		ApprovedBy: person(r.ApprovedBy, names), Result: redactPtr(r.Result), CreatedAt: r.CreatedAt, ExecutedAt: r.ExecutedAt}
	if c := r.Check; c != nil {
		out.Check = &gen.RemediationCheck{Status: c.Status, Verdict: c.Verdict, Detail: c.Detail, CheckedAt: c.CheckedAt, DueAt: c.DueAt}
	}
	return out
}

func redactPtr(s *string) *string {
	if s == nil {
		return nil
	}
	r := redact.URLs(*s)
	return &r
}
