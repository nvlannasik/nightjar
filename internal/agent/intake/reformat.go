package intake

import (
	"context"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// UsageRecorder is *usage.Store; nil leaves token accounting off.
type UsageRecorder interface {
	Record(ctx context.Context, r usage.Row)
}

// Reformatter is reformatToConversation: one tool-less call that rewrites an RCA-shaped reply into a
// plain conversational answer. Its system prompt is minimal on purpose: the full one is what primes the
// RCA structure being removed.
type Reformatter struct {
	LLM   llm.Client // instrumented once (NewReformatter)
	Usage UsageRecorder
}

// NewReformatter wraps raw with trace.InstrumentLLM (a no-op on an already wrapped client); rec may be nil.
func NewReformatter(raw llm.Client, rec *trace.Recorder, u UsageRecorder) *Reformatter {
	return &Reformatter{LLM: trace.InstrumentLLM(raw, rec), Usage: u}
}

const reformatSystem = "You reformat DevOps chatbot replies for Slack. Output only the rewritten reply in Slack mrkdwn."

const reformatPrompt = "Rewrite this as a short conversational Slack answer (mrkdwn), at most ~10 short lines. Keep the facts and any log excerpts. " +
	"Remove the incident/RCA structure entirely (severity, root cause, evidence, ruled out, recommended actions/plans, risks, impact, confidence). " +
	"Remove kubectl/helm command instructions entirely — execution happens via the approval card, never via the user's terminal. " +
	"Remove any \"do you want me to proceed\" style closing question — if a change was requested, an approval card or a refusal follows this message automatically. " +
	"End with at most one short offer to investigate if something looked genuinely wrong.\n\n---\n\n"

// Reformat runs on the light route and records usage with NO thread ("never invent one"). The input
// comes back when the model said nothing; an error is the caller's to read as "keep the reply".
func (r *Reformatter) Reformat(ctx context.Context, text string) (string, error) {
	resp, err := r.LLM.Chat(llm.WithRoute(ctx, llm.RouteLight), []wire.Message{{Role: "user", Content: wire.Content{Text: reformatPrompt + text}}}, nil, reformatSystem)
	if err != nil {
		return "", err
	}
	if r.Usage != nil && resp.Usage != nil {
		r.Usage.Record(ctx, usage.Row{Backend: resp.Backend, Route: resp.Route, Model: resp.Model, Usage: *resp.Usage})
	}
	if out := loop.ExtractText(resp.Content); out != "" {
		return out, nil
	}
	return text, nil
}
