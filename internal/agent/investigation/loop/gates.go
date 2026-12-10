package loop

import (
	"context"
	"fmt"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// GateRecorder is the slice of *trace.Recorder the gates and the finalizer write to.
type GateRecorder interface {
	Gate(ctx context.Context, thread, name, outcome, detail string, extra map[string]any)
	ResolveNudge(thread string, res trace.NudgeResolution)
	End(thread string, payload map[string]any)
}

// GateHost is what the gates need from the runner: the thread's history, a way to add the notice that
// buys a nudge round, the playbook names (we put them in the model's context, so quoting one back is
// not an invention) and the recorder, read live.
type GateHost interface {
	History(ctx context.Context, thread string) ([]wire.Message, error)
	Append(ctx context.Context, thread string, msg wire.Message) error
	SkillNames() []string
	Trace() GateRecorder
}

// The apology texts of an empty final response; verbatim TS.
const (
	emptyMaxTokens = "⚠️ The model hit its output-token limit before writing the answer (its reasoning consumed the whole budget). Try again — or raise `LLM_MAX_TOKENS` / set `LLM_REASONING_EFFORT=low` on the llm-worker."
	emptyResponse  = "⚠️ The investigation finished but the model returned an empty response. Please re-run or rephrase the request."
)

type verdict int

const (
	pass    verdict = iota // this gate has no opinion: try the next
	nudged                 // a notice was appended: take another round
	answers                // the string is the answer
)

// gateEnv is one settle call: the host, the run, and noFetch (no tool round left for a nudge that asks
// for a FETCH), computed once like TS does.
type gateEnv struct {
	ctx     context.Context
	h       GateHost
	rc      *RunCtx
	s       *RunState
	noFetch bool
}

func (g *gateEnv) gate(name, outcome, detail string) {
	g.h.Trace().Gate(g.ctx, g.rc.ThreadID, name, outcome, detail, nil)
}

func (g *gateEnv) resolve(r trace.NudgeResolution) { g.h.Trace().ResolveNudge(g.rc.ThreadID, r) }

func (g *gateEnv) notice(text string) error {
	return g.h.Append(g.ctx, g.rc.ThreadID, wire.Message{Role: "user", Content: wire.Content{Text: text}})
}

func (g *gateEnv) hold(summary string, by HeldBy) {
	g.s.PreNudgeSummary = summary
	g.s.HeldBy = by
	g.s.ToolRoundsAtNudge = g.s.ToolRounds
}

func (g *gateEnv) hasRoom() bool { return g.s.Iterations < g.rc.MaxIterations }

// gateFn decides one gate over the answer text.
type gateFn func(g *gateEnv, summary string) (verdict, string, error)

// SettleAnswer is the model stopped talking (end_turn or max_tokens): every gate that may hold the
// answer for one more round runs here, in the order the loop always ran them. done=false means a gate
// appended its notice and the loop must take another round; otherwise answer is what to finalise.
func SettleAnswer(ctx context.Context, h GateHost, rc *RunCtx, s *RunState, resp llm.Response) (answer string, done bool, err error) {
	g := &gateEnv{ctx: ctx, h: h, rc: rc, s: s}
	v, text, err := g.settle(resp)
	if err != nil || v == nudged {
		return "", false, err
	}
	// Whichever gate let it out — including a restore of the answer a nudge interrupted — the
	// out-of-scope line never leaves under an alert. Not while the grounding gate holds an RCA.
	if s.GroundingHeld == nil && DeclinesAlert(rc.Mode, text) {
		logger.FromContext(ctx).Warn("the alert was answered with the out-of-scope line again — replacing it with a visible failure")
		g.gate("scope-decline", "replaced", jsstr.Truncate(text, 200))
		return AlertDeclinedFallback(s.ToolRounds), true, nil
	}
	grounded, ok, err := g.groundedAnswer(text)
	if err != nil || !ok {
		return "", false, err
	}
	return g.adviceChecked(grounded)
}

// settle is TS settle(): the first answer a gate lets out, or a nudge.
func (g *gateEnv) settle(resp llm.Response) (verdict, string, error) {
	summary := ExtractText(resp.Content)
	if summary == "" {
		return answers, g.emptyAnswer(resp.StopReason), nil
	}
	g.warnBroken(summary)
	g.noFetch = NoToolRoundLeft(g.s.ToolsDisabled, g.s.Iterations, g.rc.MaxIterations)
	for _, fn := range []gateFn{(*gateEnv).scopeDecline, (*gateEnv).noEvidence, (*gateEnv).logGap, (*gateEnv).lostRca,
		(*gateEnv).imageGap, (*gateEnv).rcaCompleteness, (*gateEnv).rcaWorse} {
		v, out, err := fn(g, summary)
		if err != nil || v != pass {
			return v, out, err
		}
	}
	return answers, summary, nil
}

func (g *gateEnv) emptyAnswer(stop string) string {
	// never return empty — Slack chat.postMessage rejects an empty text with `no_text`
	logger.FromContext(g.ctx).Warn(fmt.Sprintf("LLM returned an empty final response (stop=%s)", stop))
	if stop == "max_tokens" {
		return emptyMaxTokens // reasoning models can spend the whole output budget thinking
	}
	return emptyResponse
}

// warnBroken logs, never rewrites: a canned reply would hide a misconfigured tool-call parser.
func (g *gateEnv) warnBroken(summary string) {
	log := logger.FromContext(g.ctx)
	if llm.SerializedBlocks.MatchString(summary) || llm.TextToolCalls.MatchString(summary) {
		log.Warn("final answer looks like a serialized content array — the backend is likely not emitting native tool_calls (check the LLM tool-call parser). Preview: " + jsstr.Truncate(summary, 200))
	}
	tools := g.rc.Tools
	if g.s.ToolsDisabled {
		tools = nil
	}
	if llm.NamesToolOnly(summary, tools) {
		log.Warn(fmt.Sprintf("final answer is just the tool name `%s` — the backend named a tool instead of calling it. Check its tool-call parser; on LLM_PROVIDER=router this escalates instead.", strings.TrimSpace(summary)))
	}
}

// scopeDecline: first of all, an alert answered with the out-of-scope line. Not held and never
// restored — there is nothing in it to keep. Needs a call left to spend.
func (g *gateEnv) scopeDecline(summary string) (verdict, string, error) {
	s := g.s
	if s.ScopeDeclineNudged || s.GroundingHeld != nil || !g.hasRoom() || !DeclinesAlert(g.rc.Mode, summary) {
		return pass, "", nil
	}
	s.ScopeDeclineNudged = true
	logger.FromContext(g.ctx).Warn(fmt.Sprintf("the alert was answered with the out-of-scope line after %d tool round(s) — one more round", s.ToolRounds))
	g.gate("scope-decline", "nudge", fmt.Sprintf("after %d tool round(s)", s.ToolRounds))
	return nudged, "", g.notice(AlertInScopeNotice)
}

// noEvidence: an alert answered with no tool call at all has not been investigated.
func (g *gateEnv) noEvidence(summary string) (verdict, string, error) {
	s := g.s
	if !NeedsEvidence(NeedsEvidenceState{Mode: g.rc.Mode, ToolRounds: s.ToolRounds, Nudged: s.NoEvidenceNudged, ToolsDisabled: g.noFetch, Answer: summary}) {
		return pass, "", nil
	}
	s.NoEvidenceNudged = true
	s.PreNudgeSummary = summary
	s.ToolRoundsAtNudge = s.ToolRounds
	why := ""
	notice := NoEvidenceNotice
	if g.rc.Mode != ModeAlert {
		why, notice = " (the answer presented tool output it never fetched)", FabricatedEvidenceNotice
	}
	logger.FromContext(g.ctx).Warn("answered with zero tool calls — one more round to go and look" + why)
	g.gate("no-evidence", "nudge", "")
	return nudged, "", g.notice(notice)
}

// logGap is the last gate before an answer leaves: see LogGapAction for all three outcomes.
func (g *gateEnv) logGap(summary string) (verdict, string, error) {
	s, log := g.s, logger.FromContext(g.ctx)
	switch LogGapAction(LogGapState{Mode: g.rc.Mode, DemandsLogs: DemandsLogs(s.Skills), SawLogLines: s.SawLogLines, Nudged: s.LogGapNudged,
		ToolsDisabled: g.noFetch, ToolRounds: s.ToolRounds, ToolRoundsAtNudge: s.ToolRoundsAtNudge, HeldBy: s.HeldBy}) {
	case LogGapRestore:
		// Gate-agnostic on purpose: both tool-seeking gates hold their answer in the same slot.
		log.Warn(fmt.Sprintf("the extra round fetched nothing — keeping the pre-nudge answer (%d chars) over the retry's %d", len16(s.PreNudgeSummary), len16(summary)))
		g.resolve(trace.NudgeRestored)
		return answers, s.PreNudgeSummary, nil
	case LogGapNudge:
		s.LogGapNudged = true
		g.hold(summary, HeldByTools)
		names := make([]string, len(s.Skills))
		for i, k := range s.Skills {
			names[i] = k.Name
		}
		log.Info(fmt.Sprintf("answered after %d tool round(s) with no log lines, while [%s] read logs — one more round", s.ToolRounds, strings.Join(names, ", ")))
		g.gate("log-gap", "nudge", fmt.Sprintf("after %d tool round(s)", s.ToolRounds))
		return nudged, "", g.notice(LogGapNotice)
	}
	return pass, "", nil
}

// lostRca: the extra round replaced an RCA with something that is not one.
func (g *gateEnv) lostRca(summary string) (verdict, string, error) {
	s := g.s
	if !NudgeLostRca(NudgeState{Mode: g.rc.Mode, HeldBy: s.HeldBy, Before: s.PreNudgeSummary, After: summary}) {
		return pass, "", nil
	}
	logger.FromContext(g.ctx).Warn(fmt.Sprintf("the extra round replaced an RCA with something that is not one (%q) — keeping the RCA", jsstr.Truncate(summary, 80)))
	g.gate("nudge-lost-rca", "kept", jsstr.Truncate(summary, 200))
	g.resolve(trace.NudgeKeptEarlier)
	return answers, s.PreNudgeSummary, nil
}

// imageGap: second gate on the same hold slot. Evidence-driven, so safe in every mode.
func (g *gateEnv) imageGap(summary string) (verdict, string, error) {
	s := g.s
	if s.ImageGapNudged || g.noFetch || s.ToolRounds <= 0 {
		return pass, "", nil
	}
	hist, err := g.h.History(g.ctx, g.rc.ThreadID)
	if err != nil {
		return pass, "", err
	}
	repo := ImageGapRepo(summary, guards.ObservedText(hist, ""))
	if repo == "" {
		return pass, "", nil
	}
	s.ImageGapNudged = true
	g.hold(summary, HeldByTools)
	logger.FromContext(g.ctx).Info(fmt.Sprintf("answer names `%s` only as the image that failed to pull — one more round for the tag that works", repo))
	g.gate("image-gap", "nudge", repo)
	return nudged, "", g.notice(ImageGapNotice)
}

// rcaCompleteness is the only gate that does NOT want another tool round: the investigation is over,
// what is missing is writing. So not gated on ToolsDisabled; it still needs a call left to spend.
func (g *gateEnv) rcaCompleteness(summary string) (verdict, string, error) {
	s := g.s
	if s.RcaGapNudged || !g.hasRoom() || g.rc.Mode != ModeAlert || !rcatext.IsRCAResponse(summary) {
		return pass, "", nil
	}
	missing := guards.RcaGaps(summary)
	if len(missing) == 0 {
		return pass, "", nil
	}
	s.RcaGapNudged = true
	g.hold(summary, HeldByRCA)
	logger.FromContext(g.ctx).Info(fmt.Sprintf("RCA is missing %s — one more round to complete it", strings.Join(missing, ", ")))
	g.gate("rca-completeness", "nudge", strings.Join(missing, ", "))
	return nudged, "", g.notice(guards.RcaGapNotice(missing))
}

// rcaWorse: the completion round replaces what it was given, so it can lose as well as gain.
func (g *gateEnv) rcaWorse(summary string) (verdict, string, error) {
	s := g.s
	if !s.RcaGapNudged || s.PreNudgeSummary == "" || len(guards.RcaGaps(summary)) <= len(guards.RcaGaps(s.PreNudgeSummary)) {
		return pass, "", nil
	}
	logger.FromContext(g.ctx).Warn(fmt.Sprintf("the completion round came back with more missing than it was given (%s) — keeping the earlier answer", strings.Join(guards.RcaGaps(summary), ", ")))
	g.resolve(trace.NudgeKeptEarlier)
	return answers, s.PreNudgeSummary, nil
}

func len16(s string) int { return jsstr.Len16(s) }

func (g *gateEnv) alive() bool { return g.rc.now().Before(g.rc.Deadline) }
