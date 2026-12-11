package slackapp

import (
	"context"
	"log/slog"
	"strings"
)

// learnByReaction is the ✅ in an investigated thread: the same learn flow as `@agent learn`.
// Deliberately SILENT when the thread isn't a stored incident: a random ✅ anywhere in the workspace
// must never make the bot talk.
func (a *App) learnByReaction(ctx context.Context, channel, messageTs, user string) {
	// a ✅ writes human-confirmed memory, so it needs the same standing as a mention
	if !a.MayUseAgent(user) {
		slog.InfoContext(ctx, "[feedback] ✅ ignored — not in SLACK_ALLOWED_USERS", "user", user)
		return
	}
	// The reaction payload has no thread_ts: resolve the reacted message's thread root, one message in
	// one call (TS limit:1). For a reply, Slack returns that message alone and its thread_ts says where
	// it lives.
	msg, err := a.Reader.Message(ctx, channel, messageTs)
	if err != nil {
		slog.ErrorContext(ctx, "[slack] reaction-learn failed", "channel", channel, "err", err)
		return
	}
	thread := messageTs
	if msg.ThreadTS != "" {
		thread = msg.ThreadTS
	}
	id, err := a.Incidents.FindIncidentByThread(ctx, channel, thread)
	if err != nil {
		slog.ErrorContext(ctx, "[slack] reaction-learn failed", "channel", channel, "err", err)
		return
	}
	if id == 0 {
		return
	}
	// The ✅ endorses the reacted message, whoever wrote it: that is what the reaction means. The trigger
	// key is the reacted message's ts, so several ✅ on one message store once.
	result, err := a.learn(ctx, channel, thread, user, "reaction:"+messageTs, "", messageTs)
	if err != nil {
		slog.ErrorContext(ctx, "[slack] reaction-learn failed", "channel", channel, "err", err)
		return
	}
	if strings.HasPrefix(result, "📚 Already learned") { // repeat reactions stay silent too
		return
	}
	a.say(ctx, channel, thread, result)
}
