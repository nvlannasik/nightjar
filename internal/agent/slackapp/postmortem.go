package slackapp

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/agent/feedback"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// handlePostmortem is `@agent postmortem` (spec 2026-10-14-postmortem-draft-design.md §1). Queued on
// the thread like a mention, so it can't interleave with another turn writing this thread's memory,
// and tracked as mention work. The incident lookup is top-level only: a child (merged) incident
// shares its parent's thread, so this naturally resolves to the parent. It takes no semaphore.
func (a *App) handlePostmortem(ctx context.Context, ev slackx.Mention, thread string) {
	// Queued behind the alert's own investigation the draft can wait minutes, and the progress line is
	// posted only once the queue reaches it: say so now instead of going quiet.
	if a.Queue.Busy(ctx, thread) {
		a.say(ctx, ev.Channel, thread, "⏳ Postmortem queued — it starts when the investigation running in this thread finishes.")
	}
	a.queueTurn(ctx, ev.Channel, thread, "postmortem turn",
		func(tc context.Context) error {
			id, err := a.Incidents.FindIncidentByThread(tc, ev.Channel, thread)
			if err != nil || id == 0 {
				a.say(tc, ev.Channel, thread, "🤷 This thread is not an incident thread — `postmortem` works in the thread of an alert.")
				return nil
			}
			return a.writePostmortem(tc, ev.Channel, thread, id, ev.User, ev.TS, "📝 Drafting the postmortem…")
		},
		nil) // TS posted nothing of its own when the turn itself threw: the draft's own catch is the user's line
}

// AutoPostmortem is D2 (2026-11-20): a resolved incident at a severity in POSTMORTEM_AUTO_SEVERITIES
// (default `critical`, the agent's ASSESSED severity) gets its draft without anyone asking: the
// moment the thread is freshest is the moment nobody remembers to type `postmortem`. Same queue,
// same draft, same store as the command; skipped when the incident already has one (a flap that
// resolves again must not draft twice). Requested-by is nobody. It is intake.Deps.Postmortem: the
// router has tracked the work and runs this on the drain's ctx, so it blocks until the draft is done
// and tracks nothing itself.
func (a *App) AutoPostmortem(ctx context.Context, channel, thread string, incidentID int64, severity string) {
	err := a.Queue.Run(ctx, thread, func(tc context.Context) error {
		return slack.Guard(tc, "automatic postmortem", func() error {
			if a.Postmortems.Exists(tc, incidentID) {
				slog.InfoContext(tc, "[postmortem] incident resolved — a draft already exists, not drafting again", "incident", incidentID)
				return nil
			}
			slog.InfoContext(tc, "[postmortem] incident resolved — drafting automatically", "incident", incidentID, "severity", severity)
			return a.writePostmortem(tc, channel, thread, incidentID, "", "",
				"📝 "+upperFirst(severity)+" incident resolved — drafting the postmortem…")
		})
	})
	if err != nil && !slack.TurnCut(ctx, err) {
		slog.ErrorContext(ctx, "[postmortem] automatic draft failed", "incident", incidentID, "thread", thread, "err", err)
	}
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return strings.ToUpper(string(r)) + s[n:]
}

// writePostmortem is the draft itself, shared by the command and the automatic path. It runs inside
// the thread's queue. The progress line is one message, updated to say how it went.
func (a *App) writePostmortem(ctx context.Context, channel, thread string, incidentID int64, requestedBy, triggerTs, progressText string) error {
	progressTs, err := a.Poster.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: progressText})
	if err != nil {
		return err
	}
	update := func(text string) {
		if err := a.Poster.Update(ctx, slackx.Message{Channel: channel, TS: progressTs, Text: text}); err != nil {
			slog.DebugContext(ctx, "[slack] postmortem progress update failed", "thread", thread, "err", err)
		}
	}
	// A failed read is "couldn't check", not "nobody said anything": only the first means there is
	// nothing to quote, and the draft's Sources says which it was.
	humans, readable := a.postmortemHumans(ctx, channel, thread, triggerTs)
	err = slack.Guard(ctx, "postmortem draft", func() error { return a.draft(ctx, channel, thread, incidentID, requestedBy, humans, readable, update) })
	if err != nil {
		slog.ErrorContext(ctx, "[slack] postmortem draft failed", "thread", thread, "incident", incidentID, "err", err)
		if slack.TurnCut(ctx, err) || ctx.Err() != nil {
			return err // the drain cut it: its restart notice is the thread's one message
		}
		update(llm.UserFacingError(err, llm.WorkPostmortem))
	}
	return nil
}

func (a *App) postmortemHumans(ctx context.Context, channel, thread, triggerTs string) (humans []string, readable bool) {
	replies, err := a.Reader.Replies(ctx, channel, thread)
	if err != nil {
		slog.WarnContext(ctx, "[slack] postmortem: could not read the thread", "thread", thread, "err", err)
		return nil, false
	}
	return feedback.HumanStatements(replies, triggerTs, ""), true
}

func (a *App) draft(ctx context.Context, channel, thread string, incidentID int64, requestedBy string, humans []string, readable bool, update func(string)) error {
	facts, err := a.Postmortems.Facts(ctx, incidentID)
	if err != nil || facts == nil {
		// The incident row itself couldn't be read (or is gone): like any other draft failure, no LLM call
		// and nothing stored. Facts returns an error where TS returned null plus a warning; the user's
		// line is the same.
		if err != nil {
			slog.WarnContext(ctx, "[postmortem] the incident could not be read", "incident", incidentID, "err", err)
		}
		update("❌ Could not draft the postmortem: incident #" + strconv.FormatInt(incidentID, 10) + " could not be read")
		return nil
	}
	facts.Humans = humans
	if !readable {
		facts.Unavailable = append(facts.Unavailable, "Slack thread")
	}
	if facts.Humans == nil {
		facts.Humans = []string{}
	}
	md, backend, err := a.Drafter.Draft(ctx, *facts, thread)
	if err != nil {
		return err
	}
	var link *string
	if _, err := a.Postmortems.Store(ctx, incidentID, requestedBy, md, backend); err == nil {
		l := fmt.Sprintf("/incidents/%d/postmortem", incidentID)
		if a.DashboardURL != "" {
			l = a.DashboardURL + l
		}
		link = &l
	}
	if link == nil {
		update("📝 Postmortem drafted — not stored (the dashboard will not have it)")
	} else {
		update("📝 Postmortem draft ready — " + *link)
	}
	_, err = a.Poster.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: "📝 Postmortem draft — " + facts.Incident.Alertname,
		Blocks: postmortem.SlackBlocks(*facts, md, link)})
	if err == nil {
		return nil
	}
	// invalid_blocks refuses the WHOLE message: the same card goes out as plain mrkdwn rather than the
	// draft reaching nobody (the RCA card's rule).
	slog.WarnContext(ctx, "[slack] postmortem card refused, posting as text", "err", err)
	for _, part := range blocks.SplitForSlack(postmortem.SlackText(*facts, md, link), blocks.SlackMaxChars) {
		if _, err := a.Poster.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: part}); err != nil {
			return err
		}
	}
	return nil
}
