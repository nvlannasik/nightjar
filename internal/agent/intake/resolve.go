package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/feedback"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/response"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// clusterTool is one MCP read under the alert's cluster: in strict mode the label as written, the
// local cluster when there is none; in single-cluster mode nothing is bound.
func (r *Router) clusterTool(ctx context.Context, label, name string, args map[string]any) (string, error) {
	if r.Reg.Strict {
		c := orElse(label, r.Reg.Local)
		ctx = cluster.WithCluster(ctx, &c)
	}
	return r.Tools.CallTool(ctx, name, args)
}

// alertmanagerState is whether the group is firing right now, by Alertmanager, the one source for
// that. It never fails: unreadable is "unknown".
func (r *Router) alertmanagerState(ctx context.Context, labels map[string]string) alerts.State {
	raw, err := r.clusterTool(ctx, labels["cluster"], "alertmanager_get_alerts", map[string]any{})
	if err != nil {
		return alerts.StateUnknown
	}
	return alerts.StateOf(raw, labels["alertname"], labels["namespace"], labels["cluster"])
}

// HandleResolved is the resolved-alert loop: release the dedup claim (a re-fire must re-investigate),
// mark the incident resolved, and close the Slack thread with a check mark. It works on the GROUP
// identity so it lines up with the group-level firing claim.
func (r *Router) HandleResolved(ctx context.Context, labels map[string]string, resolved []correlation.AlertItem) {
	name := labelName(labels)
	r.Dedup.Clear(ctx, labels)
	thread, err := r.Store.ResolveIncident(ctx, labels)
	if err == nil && thread != nil {
		if err = r.postResolved(ctx, *thread, labels, resolved); err == nil {
			slog.InfoContext(ctx, "alert resolved — thread updated, incident marked, dedup cleared", "alert", name)
		}
	} else if err == nil {
		err = r.holdResolve(ctx, labels, resolved, name)
	}
	if err != nil {
		slog.ErrorContext(ctx, "resolved-alert handling failed", "alert", name, "err", err)
	}
}

// holdResolve is a resolve with no incident row. The row is written when the RCA is, minutes after
// the alert (live 2026-09-29: both alerts resolved mid-investigation, found nothing to mark, and
// sat open until the reconciler). So: hold it for this replica's investigation; else hand it to the
// replica that runs it, through the inflight: mirror; else nobody investigates the group and there
// is nothing to hold, so it is not kept for a later firing.
func (r *Router) holdResolve(ctx context.Context, labels map[string]string, resolved []correlation.AlertItem, name string) error {
	raw, err := response.Marshal(resolved)
	if err != nil {
		return err
	}
	key := IncidentKey(labels)
	if r.unstored.Hold(key, raw) {
		slog.InfoContext(ctx, "resolved alert arrived before its investigation finished — closing the incident once it is stored", "alert", name)
		return nil
	}
	elsewhere := r.InFlight.MarkResolved(ctx, key, raw)
	if elsewhere == "" {
		slog.DebugContext(ctx, "resolved alert has no stored unresolved incident — dedup cleared only", "alert", name)
		return nil
	}
	// Its row may have landed while we looked, after that pod checked for a held resolve, so look
	// once more. markResolved is a single UPDATE … RETURNING: only one of the two pods closes it.
	late, err := r.Store.ResolveIncident(ctx, labels)
	if err != nil {
		return err
	}
	if late == nil {
		slog.InfoContext(ctx, "resolved alert arrived while another replica investigates — handed over", "alert", name, "thread", elsewhere)
		return nil
	}
	if err := r.postResolved(ctx, *late, labels, resolved); err != nil {
		return err
	}
	slog.InfoContext(ctx, "alert resolved — closed here, its row landed while the resolve was handed over", "alert", name)
	return nil
}

func (r *Router) postResolved(ctx context.Context, t incidents.ResolvedThread, labels map[string]string, resolved []correlation.AlertItem) error {
	if r.Draining() {
		slog.WarnContext(ctx, "[intake] resolved post started after the drain — it will be dropped past WaitRouting", "thread", t.ThreadTs)
	}
	text := resolvedText(labels, resolved, r.LearnReaction)
	var blocks any
	if b := feedback.ResolvedBlocks(text, t.ID, t.HasRootCause); b != nil {
		blocks = b
	}
	m := slackx.Message{Channel: t.Channel, ThreadTS: t.ThreadTs, Text: text, Blocks: blocks}
	if _, err := r.Poster.Post(ctx, m); err != nil {
		if blocks == nil {
			return err
		}
		// invalid_blocks refuses the whole message: the resolve itself must still be said.
		slog.WarnContext(ctx, "resolve card refused, posting as text", "err", err)
		m.Blocks = nil
		if _, err := r.Poster.Post(ctx, m); err != nil {
			return err
		}
	}
	// D2: a severe incident gets its postmortem draft now, queued behind anything in the thread.
	if sev, ok := feedback.AutoPostmortem(t.ID, t.AssessedSeverity, r.AutoSeverities); ok && r.Postmortem != nil {
		bg, stop := r.TurnCtx(ctx) // the draft is thread work: tracked, and cut by the drain
		done := r.Track(slack.Accepted{Channel: t.Channel, ThreadTs: t.ThreadTs, Kind: slack.KindMention, Own: true})
		r.bg.Add(1)
		go func() {
			defer r.bg.Done()
			defer stop()
			defer done()
			_ = slack.Guard(bg, "automatic postmortem", func() error { r.Postmortem(bg, t.Channel, t.ThreadTs, t.ID, sev); return nil })
		}()
	}
	return nil
}

func resolvedText(labels map[string]string, resolved []correlation.AlertItem, reaction string) string {
	endedAt := ""
	var latest int64 = math.MinInt64
	for _, a := range resolved {
		if ms, ok := correlation.ParseDate(a.EndsAt); ok && a.EndsAt != "" && ms > latest {
			latest = ms
		}
	}
	if latest != math.MinInt64 {
		endedAt = " at `" + jsstr.ISOString(time.UnixMilli(latest)) + "`"
	}
	ns := ""
	if v := labels["namespace"]; v != "" {
		ns = " in `" + v + "`"
	}
	return fmt.Sprintf("✅ *Alert resolved* — %s%s%s. If a manual fix did it, react :%s: on the message describing it "+
		"(or mention me with `learn`) so I remember.", labelName(labels), ns, endedAt, reaction)
}

// CloseIfResolvedEarly is the other half of HandleResolved's early branch, called by the
// investigation once its incident is stored: close it if a resolve was held for it, here or on
// another replica. The group may have fired again since that resolve (joinRunning), so Alertmanager,
// the source of truth, is asked first; unreadable keeps the resolve as the last word we have.
func (r *Router) CloseIfResolvedEarly(ctx context.Context, threadTs string, labels map[string]string) {
	raw := r.unstored.Held(threadTs)
	if raw == nil {
		raw = r.InFlight.ResolvedFor(ctx, threadTs)
	}
	if raw == nil {
		return
	}
	if r.alertmanagerState(ctx, labels) == alerts.StateFiring {
		slog.InfoContext(ctx, "alert resolved mid-investigation but is firing again — incident left open", "alert", labels["alertname"], "thread", threadTs)
		return
	}
	var early []correlation.AlertItem
	_ = json.Unmarshal(raw, &early) // a held value this module wrote; an odd one only loses the end time
	thread, err := r.Store.ResolveIncident(ctx, labels)
	if err == nil && thread != nil {
		err = r.postResolved(ctx, *thread, labels, early)
		if err == nil {
			slog.InfoContext(ctx, "alert resolved — closed on store (the resolve arrived mid-investigation)", "alert", labels["alertname"])
		}
	}
	if err != nil {
		slog.ErrorContext(ctx, "closing early-resolved incident failed", "thread", threadTs, "err", err)
	}
}

// Reconciler is incidents.IncidentLifecycle's sweep.
type Reconciler interface {
	RunReconcile(ctx context.Context) ([]incidents.Reconciled, error)
}

// PostReconciled acts on what a sweep closed. Claim first, message second: a lost message is
// cosmetic, a held claim suppresses the next firing of the alert for the claim's whole TTL. So the
// claims of everything returned are released even when the sweep also returned an error, and one
// refused post does not stop the rest.
func (r *Router) PostReconciled(ctx context.Context, done []incidents.Reconciled) {
	for _, inc := range done {
		r.Dedup.Clear(ctx, inc.GroupLabels)
		if inc.Channel == "" || inc.ThreadTs == "" {
			continue
		}
		if _, err := r.Poster.Post(ctx, msg(inc.Channel, inc.ThreadTs, inc.Text)); err != nil {
			slog.ErrorContext(ctx, "reconcile: could not post the closing line", "thread", inc.ThreadTs, "err", err)
		}
	}
}

// ReconcileOnce runs one missed-resolved sweep and posts what it closed. An empty LearnReaction on
// l is filled from the router's (SLACK_LEARN_REACTION, default white_check_mark).
func (r *Router) ReconcileOnce(ctx context.Context, l incidents.IncidentLifecycle) {
	if l.LearnReaction == "" {
		l.LearnReaction = r.LearnReaction
	}
	done, err := l.RunReconcile(ctx)
	r.PostReconciled(ctx, done)
	if err != nil {
		slog.ErrorContext(ctx, "reconcile: incident reconciliation pass failed", "err", err)
	}
}

// labelName is `labels.alertname ?? "Unknown"`.
func labelName(labels map[string]string) string {
	if v, ok := labels["alertname"]; ok {
		return v
	}
	return "Unknown"
}
