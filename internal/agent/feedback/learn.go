package feedback

import (
	"context"
	"log/slog"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// LearnStore is the slice of *incidents.Store the learn flow uses.
type LearnStore interface {
	// FindIncidentByThread is 0 when the thread has no stored incident.
	FindIncidentByThread(ctx context.Context, channel, threadTs string) (int64, error)
	StoreFeedback(ctx context.Context, incidentID int64, fb incidents.Feedback) (incidents.FeedbackResult, error)
}

// Learner is `@agent learn`: map the thread to its incident, run one structured-output extraction
// over the transcript, store what the humans confirmed.
type Learner struct {
	store LearnStore
	llm   llm.Client
	usage *usage.Store
}

// NewLearner wraps client with the trace recorder (a call under a thread's correlation id is
// recorded). rec and us may be nil.
func NewLearner(store LearnStore, client llm.Client, rec *trace.Recorder, us *usage.Store) *Learner {
	return &Learner{store: store, llm: trace.InstrumentLLM(client, rec), usage: us}
}

// Learn returns the reply for the thread. humanText is what humans wrote (HumanStatements joined):
// both the precondition and the check. With nothing in it there is nothing to extract, and an
// extracted cause must trace back to it (incident 208: neither was enforced, and the agent's own
// hallucinated RCA was stored as "confirmed by on-call"). An error is a failed lookup or LLM call.
func (l *Learner) Learn(ctx context.Context, channel, threadTs, triggerUser, triggerTs, transcript, humanText string) (string, error) {
	log := logger.FromContext(ctx)
	id, err := l.store.FindIncidentByThread(ctx, channel, threadTs)
	if err != nil {
		return "", err
	}
	if id == 0 {
		return "🤷 This thread isn't linked to a stored incident — I can only learn from alert threads I investigated (and stored).", nil
	}
	if jsstr.Trim(humanText) == "" {
		log.Info("[learn] nothing a human stated in the thread — no extraction", slog.Int64("incident", id))
		return "🤷 Nothing a human stated in this thread yet, so there is nothing to learn — I don't learn from my own analysis. Write the actual root cause or fix here (or ✅ the message that has it), then mention me with `learn`.", nil
	}
	ctx = logger.WithCorrelationID(ctx, threadTs)
	resp, err := l.llm.Chat(ctx, []wire.Message{{Role: "user", Content: wire.Content{Text: BuildExtractionPrompt(transcript)}}}, nil, ExtractionSystem)
	if err != nil {
		return "", err
	}
	if resp.Usage != nil && l.usage != nil {
		l.usage.Record(ctx, usage.Row{ThreadTs: threadTs, Backend: resp.Backend, Route: resp.Route, Model: resp.Model, Usage: *resp.Usage})
	}
	parsed := ParseFeedbackJSON(loop.ExtractText(resp.Content))
	if parsed == nil {
		return "🤷 I couldn't find a concrete conclusion in this thread yet. State the actual root cause / action taken in the thread, then mention me with `learn` again.", nil
	}
	extracted := TracesToHumans(*parsed, humanText)
	if extracted == nil {
		log.Warn("[learn] extraction named nothing a human wrote — refused", slog.Int64("incident", id), slog.String("extracted", jsstr.Truncate(firstOf(parsed), 160)))
		return "🤷 What I extracted came from my own messages, not from anything a human wrote here, so I did not store it as confirmed. State the root cause or fix in your own words, then mention me with `learn`.", nil
	}
	// triggerTs is the learn message's ts: the same trigger can never store twice. The excerpt is provenance.
	res, err := l.store.StoreFeedback(ctx, id, incidents.Feedback{SlackUser: triggerUser, TriggerKey: triggerTs, RawExcerpt: jsstr.Tail16(transcript, 2000),
		ConfirmedRootCause: extracted.ConfirmedRootCause, ActionTaken: extracted.ActionTaken, Outcome: extracted.Outcome})
	if err != nil {
		log.Error("[learn] storing feedback failed", slog.Int64("incident", id), slog.Any("err", err))
		res = incidents.FeedbackFailed // whatever result came with it: nothing was learned
	}
	switch res {
	case incidents.FeedbackDuplicate:
		return "📚 Already learned from this exact trigger.", nil
	case incidents.FeedbackFailed:
		return "⚠️ Failed to store the feedback — check the agent logs.", nil
	}
	log.Info("[learn] stored", slog.Int64("incident", id), slog.Bool("cause", extracted.ConfirmedRootCause != nil), slog.Bool("action", extracted.ActionTaken != nil), slog.String("outcome", extracted.Outcome))
	return learnedReply(extracted), nil
}

func learnedReply(e *Extracted) string {
	orNone := func(p *string) string {
		if p == nil {
			return "_not stated_"
		}
		return *p
	}
	return strings.Join([]string{
		"📚 *Learned* — I'll recall this on future similar incidents:",
		"• Root cause: " + orNone(e.ConfirmedRootCause),
		"• Action taken: " + orNone(e.ActionTaken),
		"• Outcome: `" + e.Outcome + "`",
		"_Got it wrong? Correct it in the thread and mention me with `learn` again._",
	}, "\n")
}

func firstOf(e *Extracted) string {
	if e.ConfirmedRootCause != nil {
		return *e.ConfirmedRootCause
	}
	if e.ActionTaken != nil {
		return *e.ActionTaken
	}
	return ""
}
