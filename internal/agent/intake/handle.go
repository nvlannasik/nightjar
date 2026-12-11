package intake

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Payload is one Alertmanager webhook: one group.
type Payload struct {
	GroupLabels       map[string]string       `json:"groupLabels"`
	CommonLabels      map[string]string       `json:"commonLabels"`
	CommonAnnotations map[string]string       `json:"commonAnnotations"`
	Alerts            []correlation.AlertItem `json:"alerts"`
}

func byStatus(as []correlation.AlertItem, status string) []correlation.AlertItem {
	var out []correlation.AlertItem
	for _, a := range as {
		if a.Status == status {
			out = append(out, a)
		}
	}
	return out
}

// alertNameOf is `groupLabels.alertname ?? firing[0].labels.alertname ?? "Unknown"`.
func alertNameOf(group map[string]string, firing []correlation.AlertItem) string {
	if v, ok := group["alertname"]; ok {
		return v
	}
	if len(firing) > 0 {
		if v, ok := firing[0].Labels["alertname"]; ok {
			return v
		}
	}
	return "Unknown"
}

// startsAt is the group's start: the earliest alert startsAt, never later than now (ms).
func (r *Router) startsAt(firing []correlation.AlertItem) int64 {
	at := r.Now().UnixMilli()
	for _, a := range firing {
		if ms, ok := correlation.ParseDate(a.StartsAt); ok && ms < at {
			at = ms
		}
	}
	return at
}

// HandleAlert routes one webhook. The caller has acknowledged it already; this returns when the
// group is routed (an investigation is queued by then, not finished). Routing, in TS order: the
// dedup claim, a running investigation of the group, its still-open incident, a flap, subject
// correlation, call-graph correlation, then a new thread and the investigation.
func (r *Router) HandleAlert(ctx context.Context, p Payload) {
	if r.Channel == "" {
		slog.WarnContext(ctx, "SLACK_ALERT_CHANNEL not set, skipping")
		return
	}
	firing, resolved := byStatus(p.Alerts, "firing"), byStatus(p.Alerts, "resolved")
	slog.InfoContext(ctx, "alert webhook received", "firing", len(firing), "resolved", len(resolved))
	if len(firing) == 0 {
		if len(resolved) > 0 {
			r.HandleResolved(ctx, correlation.GroupIdentity(p.CommonLabels, p.GroupLabels, resolved), resolved)
		}
		return
	}
	labels := correlation.GroupIdentity(p.CommonLabels, p.GroupLabels, firing)
	name := alertNameOf(labels, firing)
	// The claim is on the GROUP identity: a re-fire within 12 h is suppressed as a unit, and with
	// several replicas only the first investigates. Past it, with the incident open, continueOpen.
	if !r.Dedup.ShouldProcess(ctx, labels) {
		slog.InfoContext(ctx, "duplicate alert group suppressed", "alert", name, "firing", len(firing))
		return
	}
	// A panic past the claim is the pod's death and a claim held for 12 h: it is an error, and the claim
	// is released so the next Alertmanager repeat routes the group again.
	if err := slack.Guard(ctx, "alert routing", func() error { r.route(ctx, p, labels, firing, name); return nil }); err != nil {
		r.Dedup.Clear(context.WithoutCancel(ctx), labels)
	}
}

// route is HandleAlert past the claim.
func (r *Router) route(ctx context.Context, p Payload, labels map[string]string, firing []correlation.AlertItem, name string) {
	// Resolved the way buildGroupAlertText resolves it, so the row and the card never disagree. Kept
	// out of labels: the dedup fingerprint is every key in that map.
	sev := severityOf(labels, firing[0])
	slog.InfoContext(ctx, "processing alert group", "alert", name, "severity", derefOr(sev, "unknown"), "firing", len(firing))
	text := correlation.BuildGroupAlertText(labels, firing, p.CommonAnnotations)
	if r.routeToExisting(ctx, channelCtx{r.Channel, labels, firing, name, text, sev}) {
		return
	}
	r.startInvestigation(ctx, labels, firing, name, text, sev)
}

type channelCtx struct {
	channel string
	labels  map[string]string
	firing  []correlation.AlertItem
	name    string
	text    string
	sev     *string
}

func severityOf(labels map[string]string, first correlation.AlertItem) *string {
	if v, ok := labels["severity"]; ok {
		return &v
	}
	if v, ok := first.Labels["severity"]; ok {
		return &v
	}
	return nil
}

func derefOr(p *string, d string) string {
	if p == nil {
		return d
	}
	return *p
}

// routeToExisting is the steps that put the group into a thread that already exists. Each fails
// open: an error is a warning and the next step.
func (r *Router) routeToExisting(ctx context.Context, c channelCtx) bool {
	steps := []struct {
		name string
		run  func() (bool, error)
	}{
		{"running-investigation", func() (bool, error) { return r.joinRunning(ctx, c.labels, c.firing, c.name) }},
		{"open-incident", func() (bool, error) { return r.continueOpen(ctx, c.labels, c.name) }},
		{"flap", func() (bool, error) { return r.reopenFlap(ctx, c.labels, c.name) }},
		{"subject", func() (bool, error) { return r.correlateSubject(ctx, c) }},
		{"correlation", func() (bool, error) { return r.correlate(ctx, c) }},
	}
	for _, s := range steps {
		done, err := s.run()
		if err != nil {
			slog.WarnContext(ctx, "alert routing step failed, taking the next path", "step", s.name, "alert", c.name, "err", err)
			continue
		}
		if done {
			return true
		}
	}
	return false
}

// startInvestigation posts the thread, registers the run and hands it to the Investigator. If the
// post fails the dedup claim is released, or Alertmanager's repeat would be suppressed for 12 h and
// a real incident never investigated.
func (r *Router) startInvestigation(ctx context.Context, labels map[string]string, firing []correlation.AlertItem, name, text string, sev *string) {
	// Past the drain nothing may start: its turn would be cut at once, with no notice and no resume job,
	// and the claim would hold the group for 12 h. The next Alertmanager repeat reaches the next pod.
	if r.Draining() {
		r.Dedup.Clear(context.WithoutCancel(ctx), labels)
		slog.WarnContext(ctx, "shutting down — alert group not started, dedup claim released for the next pod", "alert", name)
		return
	}
	threadTs, noticeTs, err := r.postThread(ctx, text)
	if err != nil {
		r.Dedup.Clear(ctx, labels)
		slog.ErrorContext(ctx, "could not post alert group — dedup claim released so the next Alertmanager repeat retries; the alert is NOT investigated",
			"alert", name, "channel", r.Channel, "err", err)
		return
	}
	subjects := correlation.DistinctSubjects(firing)
	var service []string
	if subjects != nil {
		service = subjects.Values
	}
	changeSubjects := append([]string{}, service...)
	for _, a := range firing {
		if p := a.Labels["pod"]; p != "" {
			changeSubjects = append(changeSubjects, p)
		}
	}
	hint := ""
	if r.DelegationHint != nil {
		hint = r.DelegationHint(subjects)
	}
	slog.InfoContext(ctx, "group subjects", "subjects", describeSubjects(subjects, firing), "delegation_hint_emitted", hint != "")
	at := r.startsAt(firing)
	job := Job{
		Channel: r.Channel, ThreadTs: threadTs, IssueText: text, Labels: labels, Delegation: hint, AlertSeverity: sev,
		ChangeScope: alerts.ChangeScope{AlertAt: jsstr.ISOString(time.UnixMilli(at)), Subjects: changeSubjects, ServiceSubjects: append([]string{}, service...)},
		NoticeTs:    noticeTs,
		Running: alerts.InFlightEntry{
			Key: IncidentKey(labels), Channel: r.Channel, Namespace: labels["namespace"], Subjects: service, StartedAt: at,
			Alertname: name, Cluster: labels["cluster"], Keys: correlation.SubjectOf(labels).Keys,
		},
	}
	r.Register(ctx, job)
	r.Investigator.Investigate(context.WithoutCancel(ctx), job)
}

func (r *Router) postThread(ctx context.Context, text string) (threadTs, noticeTs string, err error) {
	if threadTs, err = r.Poster.Post(ctx, msg(r.Channel, "", text)); err != nil {
		return "", "", err
	}
	noticeTs, err = r.Poster.Post(ctx, msg(r.Channel, threadTs, ":pepe-hacker: Auto-investigating..."))
	return threadTs, noticeTs, err
}

func describeSubjects(s *correlation.Subjects, firing []correlation.AlertItem) string {
	if s != nil {
		return s.Key + "=[" + strings.Join(s.Values, ", ") + "]"
	}
	seen := map[string]bool{}
	var keys []string
	for _, a := range firing {
		for k := range a.Labels {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sortStrings(keys)
	return "none (labels: " + strings.Join(keys, ", ") + ")"
}
