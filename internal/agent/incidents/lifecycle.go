package incidents

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Memory is the slice of the incident store the lifecycle uses (*Store satisfies it).
type Memory interface {
	ListUnresolved(ctx context.Context, minAgeSeconds, limit int) ([]UnresolvedIncident, error)
	NoteClearedSeen(ctx context.Context, ids []int64) error
	ResetClearedSeen(ctx context.Context, ids []int64) error
	MarkResolvedByID(ctx context.Context, id int64, by string) (*ResolvedIncident, error)
	ReopenByID(ctx context.Context, id int64, by string) (*ResolvedIncident, error)
	FindIncidentByThread(ctx context.Context, channel, threadTs string) (int64, error)
}

// AlertSource is the one MCP read the sweeper makes (pkg/mcpclient.Tools satisfies it).
type AlertSource interface {
	CallTool(ctx context.Context, name string, args map[string]any) (string, error)
}

// IncidentLifecycle is the incident's life after the RCA: the missed-resolved sweeper and on-call's
// explicit status commands. (`@agent learn` is the feedback port's.)
type IncidentLifecycle struct {
	Mem           Memory
	MCP           AlertSource
	Reg           cluster.Registry
	Cfg           config.Reconcile
	LearnReaction string           // SLACK_LEARN_REACTION, named in the resolved message
	Now           func() time.Time // nil = time.Now
}

// Reconciled is one incident the sweeper closed: what to say, and the label set whose dedup claim
// has to be released. Channel and ThreadTs are empty on a row with no Slack link: there is nothing
// to post, the claim still has to go.
type Reconciled struct {
	Channel, ThreadTs string
	GroupLabels       map[string]string
	Text              string
}

// fallbackLabels is the dedup identity of a row stored before migrations/007 (no group_labels):
// alertname plus a non-empty namespace, which hashes differently from the claim, so releasing it is
// best-effort there. A stored ” namespace is dropped exactly as TS drops it.
func fallbackLabels(alertname string, ns *string) map[string]string {
	l := map[string]string{"alertname": alertname}
	if ns != nil && *ns != "" {
		l["namespace"] = *ns
	}
	return l
}

func labelsOf(r *ResolvedIncident) map[string]string {
	if r.GroupLabels != nil {
		return r.GroupLabels
	}
	return fallbackLabels(r.Alertname, r.Namespace)
}

func inNS(prefix string, ns *string) string {
	if ns == nil || *ns == "" {
		return ""
	}
	return prefix + "`" + *ns + "`"
}

// isoMillis is JS toISOString.
func isoMillis(t *time.Time) string {
	if t == nil {
		return "null"
	}
	return jsstr.ISOString(*t)
}

// RunReconcile is the missed-resolved sweeper. Alertmanager's resolved webhook fires once and is
// acked before it is processed, so one failure strands the incident as firing and never releases its
// dedup claim, which suppresses the next real firing for the claim's whole TTL. This asks Alertmanager
// instead. It returns what to post and which claims to release; Slack stays with the caller. A store
// error mid-way returns what was closed so far with the error, so those claims are still released.
func (l *IncidentLifecycle) RunReconcile(ctx context.Context) ([]Reconciled, error) {
	if !l.Cfg.Enabled {
		return nil, nil
	}
	cands, err := l.Mem.ListUnresolved(ctx, l.Cfg.MinAgeSeconds, l.Cfg.BatchLimit)
	if err != nil || len(cands) == 0 {
		return nil, err
	}
	// One read for the batch. An unreadable response is no evidence at all: the pass ends.
	raw, err := l.MCP.CallTool(ctx, "alertmanager_get_alerts", map[string]any{})
	if err != nil {
		slog.WarnContext(ctx, "reconcile: Alertmanager unreadable, unresolved incidents left untouched", "candidates", len(cands), "err", err)
		return nil, nil
	}
	if !AlertsReadable(raw) {
		slog.WarnContext(ctx, "reconcile: Alertmanager response truncated or unparseable, pass skipped", "candidates", len(cands))
		return nil, nil
	}
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	confirm := time.Duration(l.Cfg.ConfirmSeconds) * time.Second
	var confirming, reset []int64
	var closing []UnresolvedIncident
	for _, inc := range cands {
		// dev and stg can share an alertname+namespace, so the combined response is filtered by the
		// incident's own cluster, never the thread's.
		cl := ""
		if l.Reg.Strict {
			cl = cluster.StoredCluster(str(inc.Cluster), l.Reg)
		}
		state := alerts.StateOf(raw, inc.Alertname, str(inc.Namespace), cl)
		switch DecideReconcile(state, inc.ClearedSeenAt, confirm, now) {
		case ActConfirming:
			confirming = append(confirming, inc.ID)
		case ActReset:
			reset = append(reset, inc.ID)
		case ActResolve:
			closing = append(closing, inc)
		}
	}
	if err := l.Mem.NoteClearedSeen(ctx, confirming); err != nil {
		return nil, err
	}
	if err := l.Mem.ResetClearedSeen(ctx, reset); err != nil {
		return nil, err
	}
	if len(confirming) > 0 {
		slog.InfoContext(ctx, "reconcile: incidents seen cleared, confirming", "count", len(confirming), "seconds", l.Cfg.ConfirmSeconds)
	}
	return l.close(ctx, closing)
}

func (l *IncidentLifecycle) close(ctx context.Context, closing []UnresolvedIncident) ([]Reconciled, error) {
	var out []Reconciled
	for _, inc := range closing {
		// Losing the race against another replica returns no row: that replica posts, not us.
		row, err := l.Mem.MarkResolvedByID(ctx, inc.ID, "reconciler")
		if err != nil {
			return out, err
		}
		if row == nil {
			continue
		}
		since := isoMillis(inc.ClearedSeenAt)
		slog.InfoContext(ctx, "reconcile: incident closed, the resolved webhook never arrived",
			"incident", inc.ID, "alertname", row.Alertname, "namespace", str(row.Namespace), "clearedSeenAt", since)
		out = append(out, Reconciled{
			Channel: row.Channel, ThreadTs: row.ThreadTs, GroupLabels: labelsOf(row),
			Text: fmt.Sprintf("✅ *Alert resolved* — `%s`%s. Alertmanager has not been holding it since `%s`; its resolved notification never reached me, "+
				"so I reconciled this from Alertmanager's current state. Wrong? Mention me with `reopen` in this thread. "+
				"If a manual fix did it, react :%s: on the message describing it (or mention me with `learn`) so I remember.",
				row.Alertname, inNS(" in ", row.Namespace), since, l.LearnReaction),
		})
	}
	return out, nil
}

// StatusReply is the thread reply to a status command, plus on a close the dedup claim to release:
// leaving it held is what would suppress the alert's next firing.
type StatusReply struct {
	Text       string
	ClearDedup map[string]string
}

// SetStatus applies on-call's word, which overrides both the webhook and the sweeper: the engineer in
// the thread knows what neither can see. Deterministic, no LLM call.
func (l *IncidentLifecycle) SetStatus(ctx context.Context, channel, threadTs, by string, cmd StatusCommand) (StatusReply, error) {
	id, err := l.Mem.FindIncidentByThread(ctx, channel, threadTs)
	if err != nil {
		return StatusReply{}, err
	}
	if id == 0 {
		return StatusReply{Text: "🤷 This thread isn't linked to a stored incident — I can only change the status of alert threads I investigated (and stored)."}, nil
	}
	if cmd == CmdReopen {
		row, err := l.Mem.ReopenByID(ctx, id, by)
		if err != nil {
			return StatusReply{}, err // an error carries no text: the caller says "could not change the status"
		}
		if row == nil {
			return StatusReply{Text: "ℹ️ This incident is already open (firing) — nothing to reopen."}, nil
		}
		slog.InfoContext(ctx, "status: incident reopened", "incident", id, "alertname", row.Alertname, "by", by)
		return StatusReply{Text: fmt.Sprintf("🚨 *Reopened* — `%s` is marked firing again on <@%s>'s call. "+
			"Alertmanager may still consider it resolved, so the automatic sweeper will not close it again until it sees the alert clear twice on its own.",
			row.Alertname, by)}, nil
	}
	row, err := l.Mem.MarkResolvedByID(ctx, id, by)
	if err != nil {
		return StatusReply{}, err
	}
	if row == nil {
		return StatusReply{Text: "ℹ️ This incident is already marked resolved."}, nil
	}
	slog.InfoContext(ctx, "status: incident resolved", "incident", id, "alertname", row.Alertname, "by", by)
	return StatusReply{
		Text: fmt.Sprintf("✅ *Marked resolved* by <@%s> — `%s`%s. The dedup claim is released, so the next firing of this alert gets a fresh investigation. "+
			"Mention me with `reopen` if it comes back. If a manual fix did it, mention me with `learn` so I remember what worked.",
			by, row.Alertname, inNS(" in ", row.Namespace)),
		ClearDedup: labelsOf(row),
	}, nil
}

var _ Memory = (*Store)(nil)
