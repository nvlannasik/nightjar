package slackapp

import (
	"context"
	"log/slog"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/feedback"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

var (
	learnRE  = regexp.MustCompile(`(?i)^learn\b`)
	digestRE = regexp.MustCompile(`(?i)^(health[` + jsstr.SpaceClass + `]+)?digest[` + jsstr.SpaceClass + `]*[.!?]*$`)
)

// command runs the mentions that are commands, not questions: learn, digest, postmortem, and on-call's
// resolved/reopen. true = the mention was one and has been answered (or queued).
func (a *App) command(ctx context.Context, ev slackx.Mention, thread, text string) bool {
	switch {
	case learnRE.MatchString(text):
		// `@agent learn` is on-call feedback learning: extract the thread's confirmed conclusion into
		// durable memory. No agentic loop. "learn dihiraukan aja" ("ignore learn for now") is not a
		// request to learn (incident 208).
		if feedback.LearnIntent(text) == "declined" {
			a.say(ctx, ev.Channel, thread, "👍 OK — nothing learned from this thread.")
			return true
		}
		a.handleLearn(ctx, ev, thread)
		return true
	case digestRE.MatchString(text):
		a.onDemandDigest(ctx, ev.Channel, thread)
		return true
	}
	switch postmortem.Intent(text) {
	case postmortem.IntentDeclined:
		a.say(ctx, ev.Channel, thread, "👍 OK — no postmortem for now.")
		return true
	case postmortem.IntentPostmortem:
		a.handlePostmortem(ctx, ev, thread)
		return true
	}
	// `resolved` / `reopen` is on-call's word on the incident's status, which beats both the webhook and
	// the sweeper. Only inside a thread that maps to a stored incident: anywhere else "resolved" is just a
	// word in a sentence, and the mention falls through to the normal agent flow.
	if cmd := incidents.ParseStatusCommand(text); cmd != "" {
		return a.handleStatus(ctx, ev.Channel, thread, orUnknown(ev.User), cmd)
	}
	return false
}

// onDemandDigest is the daily health digest on request, in this thread. Built by code from data, no
// investigation; the scheduled one is the same text in the alert channel.
func (a *App) onDemandDigest(ctx context.Context, channel, thread string) {
	var text string
	var err error
	if a.Digest != nil {
		text, err = a.Digest(ctx, a.Now())
	} else {
		err = errNoDigest
	}
	if err != nil {
		slog.ErrorContext(ctx, "[digest] on-demand digest failed", "err", err)
		a.say(ctx, channel, thread, "❌ Could not build the digest — see the agent log.")
		return
	}
	a.say(ctx, channel, thread, text)
}

// handleLearn is `@agent learn` (docs/DESIGN_oncall_feedback_learning.md).
func (a *App) handleLearn(ctx context.Context, ev slackx.Mention, thread string) {
	if ev.ThreadTS == "" {
		a.say(ctx, ev.Channel, thread, "Use `learn` inside an incident thread (reply to the alert I investigated), so I know which incident to learn from.")
		return
	}
	result, err := a.learn(ctx, ev.Channel, thread, orUnknown(ev.User), ev.TS, ev.TS, "")
	if err != nil {
		slog.ErrorContext(ctx, "[slack] learn failed", "thread", thread, "err", err)
		// missing_scope = reading the thread needs history scopes the app wasn't granted
		text := llm.UserFacingError(err, llm.WorkLearn)
		if strings.Contains(err.Error(), "missing_scope") {
			text = "⚠️ I can't read this thread: the Slack app is missing the `channels:history` scope (`groups:history` for private channels). Add it under *OAuth & Permissions* and reinstall the app, then try `learn` again."
		}
		a.say(ctx, ev.Channel, thread, text)
		return
	}
	a.say(ctx, ev.Channel, thread, result)
}

// learn reads the thread and runs the learner. humansTrigger is the learn message's ts (what follows
// it counts), endorsed the ts of a message a ✅ put its check on; the trigger key is triggerTs.
func (a *App) learn(ctx context.Context, channel, thread, user, triggerTs, humansTrigger, endorsed string) (string, error) {
	if a.Learner == nil {
		return "", errNoLearner
	}
	replies, err := a.Reader.Replies(ctx, channel, thread)
	if err != nil {
		return "", err
	}
	transcript := feedback.BuildTranscript(replies, feedback.DefaultTranscriptMax)
	human := strings.Join(feedback.HumanStatements(replies, humansTrigger, endorsed), "\n")
	return a.Learner.Learn(ctx, channel, thread, user, triggerTs, transcript, human)
}

// handleStatus returns false when the thread is not a stored incident, so the caller falls through to
// the agent instead of answering "I can't do that" to what was probably an ordinary message.
func (a *App) handleStatus(ctx context.Context, channel, thread, user string, cmd incidents.StatusCommand) bool {
	id, err := a.Incidents.FindIncidentByThread(ctx, channel, thread)
	if err != nil || id == 0 || a.Statuses == nil {
		return false
	}
	r, err := a.Statuses.SetStatus(ctx, channel, thread, user, cmd)
	if err != nil {
		slog.ErrorContext(ctx, "[status] could not change the status", "command", string(cmd), "incident", id, "err", err)
		a.say(ctx, channel, thread, "⚠️ Could not change the incident status — check the agent logs.")
		return true
	}
	// Released before the message goes out: a failed Slack post is cosmetic, a held claim silently
	// suppresses the alert's next firing.
	if r.ClearDedup != nil && a.Dedup != nil {
		a.Dedup.Clear(ctx, r.ClearDedup)
	}
	a.say(ctx, channel, thread, r.Text)
	return true
}
