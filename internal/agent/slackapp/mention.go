package slackapp

import (
	"context"
	"log/slog"
	"regexp"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

var mentionTag = regexp.MustCompile(`<@[^>]+>`)

const deniedText = ":denied: You're not registered to use this agent (SLACK_ALLOWED_USERS). Ask the on-call to add you."

// mention is one accepted app_mention, after the commands had their say.
type mention struct {
	channel, thread, user, ts, text string
	message                         string // text under the [USER MESSAGE …] marker
}

// Mention is an app_mention event (TS MentionFlow.handleMention). It answers what needs no turn (the
// allowlist refusal, the greeting, the commands) and queues the rest on the thread.
func (a *App) Mention(ctx context.Context, ev slackx.Mention) {
	ctx, stop := a.TurnCtx(ctx) // see App: Run's ctx ends at SIGTERM, the handler's work at the drain's end
	defer stop()
	thread := ev.ThreadTS
	if thread == "" {
		thread = ev.TS
	}
	text := jsstr.Trim(mentionTag.ReplaceAllString(ev.Text, ""))
	// The raw text, before the marker: the Issue preview inside Investigate starts with it.
	slog.InfoContext(ctx, "[slack] mention received", "channel", ev.Channel, "thread", thread, "user", orUnknown(ev.User), "text", jsstr.Truncate(text, 200))
	if !a.MayUseAgent(ev.User) {
		a.refuse(ctx, ev)
		return
	}
	if text == "" {
		a.say(ctx, ev.Channel, thread, "Hi! Describe the issue you want me to investigate.")
		return
	}
	if a.command(ctx, ev, thread, text) {
		return
	}
	a.queueMention(ctx, ev.Channel, thread, ev.User, ev.TS, text, nil)
}

// queueMention is what an accepted mention becomes, whichever door it came through: the On it line and its turn
// on the thread's queue. over, when not nil, runs when the turn is over however it ended (see queueTurn).
func (a *App) queueMention(ctx context.Context, channel, thread, user, ts, text string, over func()) {
	a.say(ctx, channel, thread, ":pepe-hacker: On it...")
	// The channel is what a question from outside Slack needs to answer in a thread the incidents do not know. After
	// the On it line: a slow Valkey delays nothing that was fast before.
	if err := a.Mem.SetChannel(ctx, thread, channel); err != nil {
		slog.WarnContext(ctx, "[slack] could not note the thread's channel", "thread", thread, "err", err)
	}
	// Per-message mode marker, the [FOLLOW-UP] prefix's mechanism: distant system-prompt rules alone
	// don't hold, the model defaults to RCA format for any first message. The alert clause restates what
	// the thread is about next to the question.
	m := mention{channel: channel, thread: thread, user: user, ts: ts, text: text,
		message: prompts.MentionMarker(text, a.alertIdentity(ctx, channel, thread))}
	// Serialised per thread: the card and the notices this turn produces land before the next turn in the
	// same conversation starts, and previousReply is read after the previous turn finished writing it.
	a.queueTurn(ctx, channel, thread, "mention turn",
		func(tc context.Context) error { return a.mentionTurn(tc, m) },
		func(tc context.Context, err error) {
			slog.ErrorContext(tc, "[slack] investigation failed", "thread", thread, "err", err)
			a.say(tc, channel, thread, llm.UserFacingError(err, llm.WorkMention))
		}, over)
}

func (a *App) refuse(ctx context.Context, ev slackx.Mention) {
	slog.WarnContext(ctx, "[slack] mention refused — not in SLACK_ALLOWED_USERS", "user", orUnknown(ev.User))
	if ev.User == "" {
		return
	}
	// Only a thread that already exists: an ephemeral in a reply-less thread is never shown.
	if err := a.Poster.Ephemeral(ctx, slackx.Message{Channel: ev.Channel, User: ev.User, ThreadTS: ev.ThreadTS, Text: deniedText}); err != nil {
		slog.WarnContext(ctx, "[slack] refusal note failed", "err", err)
	}
}

func (a *App) alertIdentity(ctx context.Context, channel, thread string) *prompts.ThreadAlert {
	id, err := a.Incidents.ThreadAlertIdentity(ctx, channel, thread)
	if err != nil {
		slog.WarnContext(ctx, "[slack] could not read the thread's alert identity", "thread", thread, "err", err)
		return nil
	}
	if id == nil {
		return nil
	}
	return &prompts.ThreadAlert{Alertname: id.Alertname, Namespace: id.Namespace}
}

// mentionTurn is one mention's turn, under the thread's lock. The cluster question is settled in code
// BEFORE anything reaches the model: a thread bound to none, or asked about another cluster than its
// own, is told so and the model is never called (Review Focus 4).
func (a *App) mentionTurn(tc context.Context, m mention) error {
	tc = logger.WithCorrelationID(tc, m.thread) // the Slack thread id joins this turn's lines to the thread
	// release is idempotent: the cluster question gives its slot back before it posts.
	release, err := a.Acquire(tc)
	if err != nil {
		return err
	}
	defer release()
	// Captured before the investigation appends this turn's own messages: a bare "ya" is an approval
	// only if the agent put a change on the table in the turn before it.
	previous := a.lastAssistantText(tc, m.thread)
	switchedFrom, cl := a.applyMentionCluster(tc, m.thread, m.text)
	if switchedFrom != "" && cl != "" {
		a.say(tc, m.channel, m.thread, cluster.ReplySwitched(switchedFrom, cl, cluster.SpeaksIndonesian(m.text)))
	}
	// A VM thread is about one VM, not a cluster: no cluster question for it.
	vm := a.applyMentionVm(tc, m.thread, m.text)
	if vm == nil {
		if ask := a.askForCluster(tc, m.thread, m.text, m.message); ask != "" {
			release()
			a.say(tc, m.channel, m.thread, ask)
			return nil
		}
	}
	// A namespace tour gets the cluster model PREFETCHED, outside the investigation like the change
	// timeline. Under the thread's cluster: the prefetch reads Kubernetes outside Investigate's own binding.
	rctx := tc
	if cl != "" {
		rctx = cluster.WithCluster(tc, &cl)
	}
	t := a.tourContext(rctx, m.thread, m.text, cl)
	return a.answer(tc, m, previous, t, vm)
}

// answer runs the investigation and posts what it returned.
func (a *App) answer(tc context.Context, m mention, previous string, t tour, vm *loop.VMTarget) error {
	investigation := guards.WantsInvestigation(m.text)
	// Plain data questions get a hard tool budget (MENTION_TOOL_ROUNDS, default 2); explicit
	// investigation requests keep the full budget. A follow-up tour gets the tour budget too.
	rounds, capped := guards.MentionBudget(m.text, guards.Rounds{Mention: a.MentionToolRounds, Tour: a.TourToolRounds})
	if t.isTour && !investigation {
		rounds, capped = a.TourToolRounds, true
	}
	msg := m.message
	if t.text != "" {
		msg = t.text + "\n\n---\n\n" + m.message
	}
	var meta *loop.RunMeta
	pr := newProgress(tc, a.Poster, m.channel, m.thread)
	defer pr.stop()
	o := loop.InvestigateOptions{Mode: loop.ModeConversation, VM: vm, OnProgress: pr.onProgress, OnComplete: func(r loop.RunMeta) { meta = &r }}
	if capped {
		o.MaxToolRounds = &rounds
	}
	if investigation {
		o.Mode = loop.ModeInvestigation
	} else {
		// Conversation-mode mentions are the cheap tier. Investigation requests and the alert path stay
		// heavy by omission: a new LLM call added later gets the strong model, not a silent downgrade.
		o.Route = llm.RouteLight
	}
	answer, err := a.Inv.Investigate(tc, m.thread, msg, o)
	if err != nil {
		return err
	}
	reply := blocks.ToMrkdwn(answer)
	pr.clear(tc)
	reply = a.Replies.ConversationReply(tc, reply, m.thread, !investigation)
	// The reply Investigate returned has the [OFFER] line stripped; memory still has it.
	offer := a.lastAssistantText(tc, m.thread)
	isRca := rcatext.IsRCAResponse(reply)
	if isRca {
		reply, _ = rcatext.StripPreface(reply) // the replay-pinned FinalizeAnswer stays as it is: the cut is made here
	}
	slog.InfoContext(tc, "[slack] response", "type", map[bool]string{true: "rca", false: "conversation"}[isRca], "thread", m.thread)
	footer := ""
	if meta != nil {
		footer = blocks.FormatRunFooter(blocks.RunFooter{DurationMs: meta.DurationMs, Rounds: meta.Rounds, ToolCalls: meta.ToolCalls,
			Model: meta.Model, Backend: meta.Backend, Route: meta.Route, Descended: meta.Descended})
	}
	if isRca {
		if err := intake.PostRca(tc, a.Poster, m.channel, m.thread, reply, blocks.RcaCard(reply, footer, "")); err != nil {
			return err
		}
		if err := a.Mem.MarkRcaSent(tc, m.thread); err != nil {
			slog.WarnContext(tc, "could not mark the thread's RCA as sent", "thread", m.thread, "err", err)
		}
	} else if reply, err = a.postConversation(tc, m, reply, footer, t); err != nil {
		return err
	}
	// The tour's cluster model is evidence too: every name in it came from a tool.
	a.Replies.WarnIfUngrounded(tc, m.channel, m.thread, reply, t.text)
	a.Replies.NotifyIfLowConfidence(tc, m.channel, m.thread, reply)
	if a.Proposer != nil {
		// Awaited, and last: the turn is not over until its card is posted, or the card lands under the next question.
		a.Proposer.ProposeAfterMention(logger.WithCorrelationID(tc, m.thread), MentionProposal{Channel: m.channel, ThreadTs: m.thread,
			UserText: m.text, Reply: reply, IsRCA: isRca, PreviousReply: previous, Offer: offer})
	}
	return nil
}

// postConversation is a conversation reply: the tour's tables first, then the reply in Slack-sized
// parts. It returns the reply as posted.
func (a *App) postConversation(tc context.Context, m mention, reply, footer string, t tour) (string, error) {
	// A cluster tour's facts are tables built from the tool's own result, posted first; the model's reply
	// below is what only it can write: what each workload is probably for.
	if t.isTour {
		inventory := a.postTourTables(tc, m.channel, m.thread)
		var facts []string
		if t.model != nil && t.ns != "" {
			a.postFlowTables(tc, m.channel, m.thread, t.model, t.ns)
			facts = flowFacts(t)
		}
		// The tables carry the facts; what the model restated of them goes.
		if inventory != "" {
			if s := blocks.StripRepeatedInventory(reply, inventory, facts...); s != "" {
				reply = s
			}
		}
	}
	// Slack hard-splits >~4000 chars and breaks code fences: split ourselves, fence-safe.
	parts := blocks.SplitForSlack(reply, blocks.SlackMaxChars)
	for i, part := range parts {
		// Footer on the LAST part only, appended to the text rather than added as a block: a
		// conversation reply is posted as plain mrkdwn, and nothing parses it back.
		if i == len(parts)-1 && footer != "" {
			part += "\n\n_" + footer + "_"
		}
		if _, err := a.Poster.Post(tc, slackx.Message{Channel: m.channel, ThreadTS: m.thread, Text: part}); err != nil {
			return reply, err
		}
	}
	return reply, nil
}
