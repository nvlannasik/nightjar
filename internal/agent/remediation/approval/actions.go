package approval

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// notAllowed is what an unlisted user sees, and only they.
const notAllowed = ":denied: You're not authorized to approve/reject remediations (SLACK_APPROVER_USERS)."

// finishTimeout bounds what follows a claimed write: the result must land even when the turn was cut.
const finishTimeout = 30 * time.Second

func finishCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
}

// OnAction is slackapp.Deps.OnAction for the approve and reject buttons (true = handled). ctx is the turn's
// (slackapp's Action derives it from the drain). The allowlist is checked FIRST; the click then replaces the
// card at each stage. Executing twice is Execute's claim to refuse, never this code's.
func (f *Flow) OnAction(ctx context.Context, a slackx.Action) bool {
	approve := a.ID == blocks.ApproveRemediation
	if !approve && a.ID != blocks.RejectRemediation {
		return false
	}
	id, ok := parseInt(a.Value)
	if a.User == "" || a.Channel == "" || a.TS == "" || !ok {
		// a click that silently does nothing is the worst thing to debug: say why
		slog.WarnContext(ctx, "[remediation] ignoring click with an incomplete payload", "approve", approve, "user", a.User, "channel", a.Channel, "ts", a.TS, "value", a.Value)
		return true
	}
	if !f.mayDecide(a.User) {
		if err := f.Poster.Ephemeral(ctx, slackx.Message{Channel: a.Channel, User: a.User, Text: notAllowed}); err != nil {
			slog.WarnContext(ctx, "[remediation] could not tell an unlisted user", "user", a.User, "err", err)
		}
		return true
	}
	if len(f.Approvers) == 0 {
		slog.WarnContext(ctx, "[remediation] no approver allowlist configured — allowing decision", "user", a.User)
	}
	var err error
	if approve {
		err = f.approve(ctx, id, a)
	} else {
		err = f.reject(ctx, id, a)
	}
	if err != nil {
		f.fail(ctx, a, err)
	}
	return true
}

func (f *Flow) reject(ctx context.Context, id int64, a slackx.Action) error {
	text, err := f.Remediation.Reject(ctx, id, a.User)
	if err != nil {
		return err
	}
	// The row is flipped: the card and the note must land even when the drain cut this turn, as approve's do.
	ctx, cancel := finishCtx(ctx)
	defer cancel()
	if err := f.setCard(ctx, a, text); err != nil {
		return err
	}
	f.note(ctx, a.ThreadTS, text)
	return nil
}

func (f *Flow) approve(ctx context.Context, id int64, a slackx.Action) error {
	// show progress at once: the MCP call may take a while
	if err := f.setCard(ctx, a, remediation.ProgressText(id, a.User)); err != nil {
		return err
	}
	res, err := f.Remediation.Execute(ctx, id, a.User)
	if err != nil {
		return err
	}
	// The write ran (or was refused) on its own ctx: the card must not stay on "Executing" because the drain
	// cut this turn, so what follows runs on a ctx that outlives it.
	ctx, cancel := finishCtx(ctx)
	defer cancel()
	// A failed card update is logged and the rest still follows: returning would skip the note, the backup
	// and the check, and `fail` would then overwrite the card of an action that ran (TS does; fixed in Go only).
	if err := f.setCard(ctx, a, res.Text); err != nil {
		slog.ErrorContext(ctx, "[remediation] could not show the result on the card", "remediation", id, "ts", a.TS, "err", err)
	}
	f.note(ctx, a.ThreadTS, res.Text)
	thread := a.ThreadTS
	if thread == "" {
		thread = a.TS
	}
	f.postBackup(ctx, id, a.Channel, thread, res)
	switch {
	case res.Target != nil:
		// Scheduled in Postgres, not on a timer in this pod: a restart between the click and the check costs nothing.
		f.Remediation.ScheduleCheck(ctx, id, a.Channel, thread, *res.Target, res.Cluster)
	case res.AwaitApply != nil:
		// A GitOps PR: nothing is live until it merges and Flux syncs, so the check waits for the workload to run what it set.
		f.Remediation.ScheduleAwaiting(ctx, id, a.Channel, thread, *res.AwaitApply)
	}
	return nil
}

// postBackup posts a deleted object's manifest where whoever approved it can reach it. The row in Postgres is
// the primary copy; this one is the only copy that survives losing that database, and a restore at 3am should
// not need DB access. Failures are logged, never returned: the object is gone and the row holds the backup.
func (f *Flow) postBackup(ctx context.Context, id int64, channel, thread string, res remediation.ExecResult) {
	if res.BackupJSON == "" {
		return
	}
	for _, part := range blocks.SplitForSlack(remediation.BackupText(id, res.BackupJSON), blocks.SlackMaxChars) {
		if err := f.say(ctx, channel, thread, part); err != nil {
			slog.ErrorContext(ctx, "[remediation] could not post the backup", "remediation", id, "err", err)
		}
	}
}

func (f *Flow) setCard(ctx context.Context, a slackx.Action, text string) error {
	return f.Poster.Update(ctx, slackx.Message{Channel: a.Channel, TS: a.TS, Text: text, Blocks: blocks.RemediationStatus(text)})
}

// fail shows an error on the card. A turn the drain cut says nothing: the shutdown notice is the thread's one
// message, and the write (if any) survives on its own ctx.
func (f *Flow) fail(ctx context.Context, a slackx.Action, err error) {
	slog.ErrorContext(ctx, "[remediation] click failed", "ts", a.TS, "err", err)
	if slack.TurnCut(ctx, err) {
		return
	}
	// if this update is swallowed the card stays frozen mid-flight: say so in the log at least
	if uerr := f.setCard(ctx, a, llm.UserFacingError(err, llm.WorkRemediation)); uerr != nil {
		slog.ErrorContext(ctx, "[remediation] card left showing a stale state — update failed", "ts", a.TS, "err", uerr)
	}
}

// parseInt is JS parseInt(s, 10): leading digits, ok=false when there are none.
func parseInt(s string) (int64, bool) {
	s = strings.TrimLeftFunc(s, jsstr.IsSpace)
	end := 0
	if end < len(s) && (s[end] == '-' || s[end] == '+') {
		end++
	}
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	n, err := strconv.ParseInt(s[:end], 10, 64)
	return n, err == nil
}
