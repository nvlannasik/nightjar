package remediation

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// Post is a message for a Slack thread.
type Post struct{ Channel, ThreadTS, Text string }

// Tick is what one poller pass hands the Slack layer: verdicts to post, and the cards the expiry sweep closed.
type Tick struct {
	Posts   []Post
	Expired []ExpiredCard
	Swept   []Swept // executions stuck past SweepAfter, closed as outcome unknown
}

// ExpiredLine is the text a swept card's Slack message is replaced with.
func ExpiredLine(c ExpiredCard) string {
	return fmt.Sprintf(":hourglass: *Expired* — nobody approved this within the window, so it was closed: %s. Nothing ran. Ask again if it still matters.", c.Summary)
}

// ExpiredNote is what the agent is told about a swept card, so "what happened to that card?" is not
// answered from the last thing it knew.
func ExpiredNote(c ExpiredCard) string {
	return fmt.Sprintf("The approval card for \"%s\" EXPIRED — nobody clicked within the window and nothing ran. It is closed; do not say it is still pending. If the change still matters it has to be proposed again.", c.Summary)
}

// VerificationNote is the thread note that follows a verdict post.
func VerificationNote(text string) string { return "Post-remediation verification: " + text }

func (r *Remediator) podHealth(ctx context.Context, t Target) (*gitops.PodHealth, error) {
	raw, err := r.Tools.CallTool(ctx, "k8s_list_pods", map[string]any{"namespace": t.Namespace})
	if err != nil {
		return nil, err
	}
	h, ok := gitops.SummarizePods(raw, t.Name)
	if !ok {
		return nil, nil
	}
	return &h, nil
}

// ScheduleCheck schedules the "did that fix it" check. The baseline is taken NOW, at approval time:
// "worse" has to mean the workload regressed while we waited. Best effort: an unreadable workload still
// gets a check (before nil), and a store failure never fails the click. clusterName is ExecResult.Cluster.
func (r *Remediator) ScheduleCheck(ctx context.Context, id int64, channel, threadTS string, t Target, clusterName string) {
	if !r.Checks.Enabled() {
		return
	}
	before, err := r.podHealth(r.onCluster(ctx, clusterName), t)
	if err != nil {
		logger.FromContext(ctx).Warn(fmt.Sprintf("[remediation] baseline snapshot for %s/%s failed: %v", t.Namespace, t.Name, err))
		before = nil
	}
	d := r.verifyDelay()
	if r.Checks.Schedule(ctx, id, channel, threadTS, t, before, d) {
		logger.FromContext(ctx).Info(fmt.Sprintf("[remediation] verification for %d due in %ds (%s/%s)", id, secs(d), t.Namespace, t.Name))
	}
}

// ScheduleAwaiting is a GitOps PR's check: watch the workload until it runs what the PR set.
func (r *Remediator) ScheduleAwaiting(ctx context.Context, id int64, channel, threadTS string, a ApplyWatch) {
	if !r.Checks.Enabled() {
		return
	}
	if r.Checks.ScheduleAwaiting(ctx, id, channel, threadTS, a.Target, a.Expect, AwaitPoll, AwaitApply) {
		logger.FromContext(ctx).Info(fmt.Sprintf("[remediation] GitOps PR %d: watching %s/%s for %s", id, a.Target.Namespace, a.Target.Name, describeExpect(&a.Expect)))
	}
}

func describeExpect(e *ApplyExpectation) string {
	if e == nil || len(e.Fields) == 0 {
		return "the PR's change"
	}
	var shown []string
	for _, f := range e.Fields[:min(3, len(e.Fields))] {
		shown = append(shown, "`"+f.Field+"="+jsstr.Truncate(jsString(f.Value), 60)+"`")
	}
	out := strings.Join(shown, ", ")
	if len(e.Fields) > 3 {
		out += fmt.Sprintf(" and %d more", len(e.Fields)-3)
	}
	return out
}

// RunDueChecks is one poller pass: claim what is due, settle each check on its own row's cluster,
// sweep the stale cards. It returns the messages instead of posting them (Slack is the caller's).
// The verdict is recorded BEFORE its message goes out: at-most-once beats telling on-call twice.
func (r *Remediator) RunDueChecks(ctx context.Context) Tick {
	var t Tick
	for _, c := range r.Checks.ClaimDue(ctx, ClaimBatch) {
		cctx := r.onCluster(ctx, c.Cluster)
		// One bad row never kills the tick; a failed row stays claimed and is retried after its lease.
		if err := safe.Call(cctx, "verification check", func() error {
			if p := r.settle(cctx, c); p != nil {
				t.Posts = append(t.Posts, *p)
			}
			return nil
		}); err != nil {
			logger.FromContext(ctx).Warn(fmt.Sprintf("[remediation] check %d failed, will retry after the lease: %v", c.ID, err))
		}
	}
	t.Expired = r.Store.ExpireStale(ctx)
	var err error
	if t.Swept, err = r.Store.SweepExecuting(ctx, SweepAfter); err != nil {
		logger.FromContext(ctx).Error(fmt.Sprintf("[remediation] stuck-execution sweep failed: %v", err))
	}
	return t
}

func (r *Remediator) settle(ctx context.Context, c Check) *Post {
	if c.Status == "awaiting" {
		return r.pollAwaitingApply(ctx, c)
	}
	post := func(v Verdict, detail string) *Post {
		return &Post{c.Channel, c.ThreadTS, verdictMessageAt(c, v, detail, r.now())}
	}
	if MaxAttemptsReached(c) {
		detail := fmt.Sprintf("verification kept failing (%d attempts) — the cluster or Alertmanager could not be read", c.Attempts)
		r.Checks.Abandon(ctx, c.ID, detail)
		return post(Inconclusive, detail)
	}
	v, detail := r.verify(ctx, c)
	r.Checks.Complete(ctx, c.ID, v, detail)
	logger.FromContext(ctx).Info(fmt.Sprintf("[remediation] check %d (remediation %d): %s — %s", c.ID, c.RemediationID, v, detail))
	return post(v, detail)
}

// verify is deterministic, no LLM. Each signal degrades on its own: a Prometheus outage must not cost
// the pod evidence, and vice versa.
func (r *Remediator) verify(ctx context.Context, c Check) (Verdict, string) {
	log := logger.FromContext(ctx)
	// Alertmanager is central and unfiltered, so the re-check rejects any OTHER cluster's record itself.
	cl := ""
	if r.strict() {
		cl = r.Clusters.Local
		if c.Cluster != "" {
			cl = c.Cluster
		}
	}
	alert := AlertNone
	if c.Alertname != "" {
		raw, err := r.Tools.CallTool(ctx, "alertmanager_get_alerts", map[string]any{})
		if err != nil {
			log.Warn(fmt.Sprintf("[remediation] alert re-check for %s failed: %v", c.Alertname, err))
			alert = AlertUnknown
		} else {
			alert = AlertState(raw, c.Alertname, c.Namespace, cl)
		}
	}
	after, err := r.podHealth(ctx, c.Target)
	if err != nil {
		log.Warn(fmt.Sprintf("[remediation] pod re-check for %s/%s failed: %v", c.Target.Namespace, c.Target.Name, err))
		after = nil
	}
	return DecideVerdict(alert, c.Before, after, c.Alertname)
}

// pollAwaitingApply is one awaiting check, once: applied -> baseline + the ordinary verification; past
// apply_by -> expired, said once, NO verdict (recall must not read an unmerged PR as a failed fix);
// anything else (not merged, or unreadable) -> look again in a minute, spending no attempt.
func (r *Remediator) pollAwaitingApply(ctx context.Context, c Check) *Post {
	where := "`" + c.Target.Namespace + "/" + c.Target.Name + "`"
	kind := c.Target.Kind
	if kind == "" {
		kind = "Deployment"
	}
	raw, err := r.Tools.CallTool(ctx, "k8s_get_resource", map[string]any{"api_version": "apps/v1", "kind": kind, "namespace": c.Target.Namespace, "name": c.Target.Name})
	if err != nil {
		logger.FromContext(ctx).Warn(fmt.Sprintf("[remediation] apply-watch read of %s/%s failed: %v", c.Target.Namespace, c.Target.Name, err))
		raw = ""
	}
	state := Unknown
	if c.Expect != nil {
		state = ApplyState(*c.Expect, raw)
	}
	if state == Applied {
		before, _ := r.podHealth(ctx, c.Target)
		d := r.verifyDelay()
		r.Checks.MarkApplied(ctx, c.ID, before, d)
		mins := math.Max(1, math.Floor(float64(secs(d))/60+0.5))
		return &Post{c.Channel, c.ThreadTS, fmt.Sprintf("🔄 *GitOps change applied* · %s now runs %s — checking in %dm whether it fixed the problem.", where, describeExpect(c.Expect), int(mins))}
	}
	if c.ApplyBy == nil || !r.now().Before(*c.ApplyBy) {
		r.Checks.Expire(ctx, c.ID, fmt.Sprintf("the PR's change (%s) was never running on %s/%s", describeExpect(c.Expect), c.Target.Namespace, c.Target.Name))
		return &Post{c.Channel, c.ThreadTS, fmt.Sprintf("⌛ *GitOps change not applied* · %s still does not run %s, 24h after the PR — so nothing was verified. Merge it (Flux syncs it) or close it.", where, describeExpect(c.Expect))}
	}
	r.Checks.WaitMore(ctx, c.ID, AwaitPoll)
	return nil
}
