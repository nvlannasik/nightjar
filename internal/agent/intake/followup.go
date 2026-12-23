package intake

import (
	"context"
	"log/slog"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/internal/agent/replytext"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Answer is the capped follow-up a merged alert asks in its parent's thread (TS followUpRelated): the
// light route, conversation mode, MENTION_TOOL_ROUNDS tool rounds, the reply post-processed and posted
// into the thread. The Router has put it on the thread's queue under the semaphore already; an error
// is for it to log, the thread has the merge line. MaxToolRounds is passed directly rather than derived
// from the question: it names "root cause", which reads as an explicit investigation request and
// would hand back an unbounded budget for what is a capped conversation-mode follow-up.
func (w *Worker) Answer(ctx context.Context, channel, threadTs, question string) error {
	rounds := w.MentionToolRounds
	answer, err := w.Runner.Investigate(ctx, threadTs, question, loop.InvestigateOptions{
		Mode: loop.ModeConversation, MaxToolRounds: &rounds, Route: llm.RouteLight,
	})
	if err != nil {
		return err
	}
	// Always conversation mode on this path: see ConversationReply's reformat contract.
	reply := w.ConversationReply(ctx, blocks.ToMrkdwn(answer), threadTs, true)
	if err := postParts(ctx, w.r.Poster, channel, threadTs, reply); err != nil {
		return err
	}
	// The same grounding check the alert path runs, with the question (which now carries the alert
	// text) as the trigger: a name from the alert payload is evidence, not an invention.
	w.WarnIfUngrounded(ctx, channel, threadTs, reply, question)
	return nil
}

// ConversationReply is the post-processing a conversation-mode reply needs before it reaches Slack,
// shared between a mention's reply and the follow-up's. reformat gates ONLY the deterministic format
// backstop (the mention path passes !investigation); the card-promise scrub is not gated by it.
func (w *Worker) ConversationReply(ctx context.Context, reply, threadTs string, reformat bool) string {
	if reformat && (rcatext.IsRCAResponse(reply) || blocks.LeaksRcaStructure(reply)) {
		// The model sometimes ignores the conversation-mode marker (the full RCA format, or plan,
		// impact and confidence sections on a simple change request): rewrite, don't ship the wall.
		slog.WarnContext(ctx, "conversation-mode reply leaked RCA structure — reformatting", "thread", threadTs)
		if w.Reformat != nil {
			if out, err := w.Reformat(ctx, reply); err == nil && out != "" {
				reply = out
			}
		}
	}
	// Conversation replies only: an RCA is parsed into sections and a dropped sentence there would be a
	// silent edit. The follow-up never makes a card either, so a promised one would be just as false.
	if !rcatext.IsRCAResponse(reply) {
		if text, n := replytext.DropCardPromises(reply); n > 0 {
			slog.WarnContext(ctx, "dropped sentences promising or excusing an approval card", "thread", threadTs, "dropped", n)
			reply = text
		}
	}
	return reply
}

func (w *Worker) gate(ctx context.Context, thread, name, outcome, detail string, extra map[string]any) {
	if w.Gates != nil {
		w.Gates.Gate(ctx, thread, name, outcome, detail, extra)
	}
}

// ungroundedNames is the resource names the answer asserts that no tool result in the thread returned.
// trigger is what code handed the run beside the tool results (the alert payload as Alertmanager sent
// it, without the recall block, which is why it can count as evidence); the playbook names ride along
// for the same reason: a name we ship is never an invention, whoever loaded it.
func (w *Worker) ungroundedNames(ctx context.Context, thread, answer, trigger string) []string {
	history, _ := w.Memory.Get(ctx, thread)
	given := trigger
	if w.SkillNames != nil {
		given = strings.Join(append([]string{trigger}, w.SkillNames()...), "\n")
	}
	gaps := guards.GroundingGaps(answer, history, given)
	if len(gaps) > 0 {
		slog.WarnContext(ctx, "answer names resources absent from every tool result", "thread", thread, "count", len(gaps), "names", strings.Join(gaps, ", "))
	}
	return gaps
}

// WarnIfUngrounded posts the grounding gaps as their own message rather than editing the answer: the
// RCA is parsed by shape downstream and a line appended past the last section is a line those parsers
// would have to be taught. Best-effort: a check that cannot run must not take the investigation down.
func (w *Worker) WarnIfUngrounded(ctx context.Context, channel, thread, answer, trigger string) {
	names := w.ungroundedNames(ctx, thread, answer, trigger)
	if len(names) == 0 {
		return
	}
	w.gate(ctx, thread, "grounding", "gap", strings.Join(names, ", "), map[string]any{"count": len(names)})
	if _, err := w.r.Poster.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: ungroundedText(names)}); err != nil {
		slog.WarnContext(ctx, "grounding warning not posted", "thread", thread, "err", err)
	}
}

// NotifyIfLowConfidence pings the on-call users when the answer rates itself Low.
func (w *Worker) NotifyIfLowConfidence(ctx context.Context, channel, thread, rca string) {
	paged, nobody := people.Paged(w.Oncall)
	if guards.ParseConfidence(rca) != "low" || nobody {
		return
	}
	mentions := make([]string, len(paged))
	for i, u := range paged {
		mentions[i] = "<@" + u + ">"
	}
	text := "⚠️ " + strings.Join(mentions, " ") + " Agent confidence is *Low* — human review recommended."
	if _, err := w.r.Poster.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: text}); err != nil {
		slog.WarnContext(ctx, "low-confidence notice not posted", "thread", thread, "err", err)
		return
	}
	slog.InfoContext(ctx, "low confidence RCA — notified on-call", "users", strings.Join(w.Oncall, ", "))
}
