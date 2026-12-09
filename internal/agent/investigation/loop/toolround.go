package loop

import (
	"context"
	"fmt"
	"slices"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// DelegateTool is the virtual tool a lead investigation calls to hand one hypothesis to a delegate
// (Task 9 owns it; the loop only needs the name to split those calls out of the round).
const DelegateTool = "delegate_investigation"

const delegateUnavailable = "Error: delegate_investigation is not available in this investigation. Investigate the hypothesis yourself with the tools you have."

func toolUses(content []wire.ContentBlock) []wire.ContentBlock {
	var out []wire.ContentBlock
	for _, c := range content {
		if c.Type == "tool_use" {
			out = append(out, c)
		}
	}
	return out
}

// toolRound is one round of tool calls: the guards, the delegates, the calls, and the playbooks the
// evidence names. Every tool_use in the response is answered in the one user message it appends.
func (i *Investigator) toolRound(ctx context.Context, run *runEnv, content []wire.ContentBlock) error {
	rc, s := run.rc, run.s
	uses := toolUses(content)

	if s.ToolsDisabled {
		// The model emitted tool_use although no tools were offered: keep the pairing intact with
		// synthesized errors and loop again.
		synth := make([]wire.ContentBlock, len(uses))
		for n, t := range uses {
			synth[n] = toolResult(t.ID, "Error: tool budget exhausted — answer with the data already gathered.")
		}
		return i.appendBlocks(ctx, rc.ThreadID, "user", synth)
	}

	executable, delegateCalls := splitDelegates(uses)
	delegateResults := i.runDelegates(ctx, run, delegateCalls)
	var refusals []wire.ContentBlock
	if rc.MaxToolRounds != NoToolBudget {
		executable, refusals = i.conversationGuards(ctx, run, executable)
	}
	i.reportProgress(ctx, run, executable, delegateCalls)

	s.TotalToolCalls += len(executable)
	var executed []wire.ContentBlock
	if len(executable) > 0 {
		executed = i.executeToolCalls(ctx, run, executable)
	}
	if !s.SawLogLines {
		s.SawLogLines = sawLogLines(executable, executed)
	}
	trimmed := budget.SanitizeContentBlocks(append(append(slices.Clone(executed), delegateResults...), refusals...))
	// Appended, never prepended: every tool_result block must come first in its user message.
	if len(executed) > 0 {
		trimmed = append(trimmed, wire.ContentBlock{Type: "text", Text: EvidenceStamp(i.d.Now())})
	}
	s.ToolRounds++
	trimmed = i.forceFinalTurn(ctx, run, trimmed)
	if err := i.appendBlocks(ctx, rc.ThreadID, "user", trimmed); err != nil {
		return err
	}
	i.selectFromEvidence(ctx, run, trimmed)
	return nil
}

// runDelegates answers the delegate calls of a round, or refuses them when no delegation is installed
// (the tool is not offered then; a model that calls it anyway still gets its tool_use answered).
func (i *Investigator) runDelegates(ctx context.Context, run *runEnv, calls []wire.ContentBlock) []wire.ContentBlock {
	if len(calls) == 0 {
		return nil
	}
	if i.delegates == nil {
		out := make([]wire.ContentBlock, len(calls))
		for n, c := range calls {
			out[n] = toolResult(c.ID, delegateUnavailable)
		}
		return out
	}
	res, saw := i.delegates.Run(ctx, run.rc, calls)
	if saw {
		run.s.SawLogLines = true
	}
	return res
}

// reportProgress is reported here rather than after the LLM call: this is the last point at which we
// know what the round will really do.
func (i *Investigator) reportProgress(ctx context.Context, run *runEnv, executable, delegates []wire.ContentBlock) {
	names := make([]string, 0, len(executable)+len(delegates))
	for _, c := range append(slices.Clone(executable), delegates...) {
		names = append(names, c.Name)
	}
	ReportProgress(run.rc.Opts.OnProgress, run.s.ToolRounds, names, func(r any) {
		logger.FromContext(ctx).Debug(fmt.Sprintf("progress callback threw, ignored: %v", r))
	})
}

// forceFinalTurn adds the ceiling's notice to the round's results and turns tools off, when a ceiling
// (the tool budget, the iteration ceiling) was reached.
func (i *Investigator) forceFinalTurn(ctx context.Context, run *runEnv, blocks []wire.ContentBlock) []wire.ContentBlock {
	rc, s := run.rc, run.s
	notice := ForcedFinalAnswer(ForcedState{ToolRounds: s.ToolRounds, MaxToolRounds: rc.MaxToolRounds, Iterations: s.Iterations,
		MaxIterations: rc.MaxIterations, Depth: rc.Depth})
	if notice == "" {
		return blocks
	}
	s.ToolsDisabled = true
	gate, msg := "iteration-ceiling", fmt.Sprintf("iteration ceiling (%d) reached after %d tool rounds — forcing final answer", rc.MaxIterations, s.ToolRounds)
	if notice == ToolBudgetNotice {
		gate, msg = "tool-budget", fmt.Sprintf("tool budget (%d rounds) reached — forcing final answer", rc.MaxToolRounds)
	}
	logger.FromContext(ctx).Info(msg)
	run.gate(ctx, i.d.Recorder, gate, "forced", "", nil)
	return append(blocks, wire.ContentBlock{Type: "text", Text: notice})
}

func splitDelegates(uses []wire.ContentBlock) (executable, delegates []wire.ContentBlock) {
	for _, u := range uses {
		if u.Name == DelegateTool {
			delegates = append(delegates, u)
		} else {
			executable = append(executable, u)
		}
	}
	return executable, delegates
}

// conversationGuards are the two rules a prompt did not hold: the model chasing anomalies into other
// namespaces, and dumping the logs of every pod a generic name matches. Each refused call is answered
// with its own tool_result.
func (i *Investigator) conversationGuards(ctx context.Context, run *runEnv, executable []wire.ContentBlock) (kept, refusals []wire.ContentBlock) {
	s := run.s
	log := logger.FromContext(ctx)
	rec := i.d.Recorder

	// Namespace scope lock: the first tool round defines the question's namespaces.
	if s.ScopeNamespaces == nil {
		s.ScopeNamespaces = guards.NamespacesOf(executable)
	} else {
		var drift int
		scopeList := joinComma(s.ScopeNamespaces)
		for _, t := range executable {
			if len(guards.OutOfScope([]wire.ContentBlock{t}, s.ScopeNamespaces)) == 0 {
				kept = append(kept, t)
				continue
			}
			drift++
			refusals = append(refusals, toolResult(t.ID, fmt.Sprintf("Error: out of scope — this question is about namespace(s) %s. Answer with the data you already have; if something outside that scope looks relevant, mention it in one line and ask the user before expanding.", scopeList)))
		}
		if drift > 0 {
			log.Info(fmt.Sprintf("blocked %d out-of-scope tool call(s) — question scope is [%s]", drift, scopeList))
			run.gate(ctx, rec, "scope-lock", "refused", scopeList, map[string]any{"count": drift})
		}
		executable = kept
	}

	// Log fan-out guard: a generic name matching many pods -> ask, don't dump.
	pods := map[string]bool{}
	for _, t := range executable {
		if t.Name == "k8s_get_pod_logs" {
			pods[podKey(t.Input["pod_name"], t.Input)] = true
		}
	}
	if len(pods) > MaxLogFanout {
		log.Info(fmt.Sprintf("log fan-out to %d pods blocked — steering to a confirmation question", len(pods)))
		run.gate(ctx, rec, "log-fanout", "refused", "", map[string]any{"pods": len(pods)})
		var rest []wire.ContentBlock
		for _, t := range executable {
			if t.Name != "k8s_get_pod_logs" {
				rest = append(rest, t)
				continue
			}
			refusals = append(refusals, toolResult(t.ID, fmt.Sprintf("Error: logs for %d different pods requested at once — ambiguous. List the matching pods (grouped by workload) and ask the user which one they want. Do not fetch all logs.", len(pods))))
		}
		executable = rest
	}
	return executable, refusals
}

// podKey tells an absent pod_name from every string, as a JS Set of `undefined` does.
func podKey(v any, input map[string]any) string {
	if _, ok := input["pod_name"]; !ok {
		return "u:"
	}
	return fmt.Sprintf("%T:%v", v, v)
}

func joinComma(ss []string) string {
	out := ""
	for n, s := range ss {
		if n > 0 {
			out += ", "
		}
		out += s
	}
	return out
}

// sawLogLines: did any log call of this round return lines (the log-gap gate's evidence).
func sawLogLines(calls, results []wire.ContentBlock) bool {
	ids := map[string]bool{}
	for _, c := range calls {
		if isLogTool(c.Name) {
			ids[c.ID] = true
		}
	}
	for _, r := range results {
		if r.Type == "tool_result" && ids[r.ToolUseID] && ReturnedLogLines(r.Content) {
			return true
		}
	}
	return false
}

// selectFromEvidence picks playbooks from what the round returned. A generic alert name ("PodNotHealthy")
// says nothing about the failure mode; the evidence ("ImagePullBackOff") does. Matched one result at a
// time, each with its own trigger window; selection keeps what is loaded, so this only ever adds.
func (i *Investigator) selectFromEvidence(ctx context.Context, run *runEnv, blocks []wire.ContentBlock) {
	s := run.s
	for _, text := range EvidenceTexts(blocks) {
		before := len(s.Skills)
		s.Skills = i.threads.SelectForThread(i.d.Skills, run.rc.ThreadID, text)
		if len(s.Skills) > before {
			var added []string
			for _, sk := range s.Skills[before:] {
				added = append(added, sk.Name)
			}
			i.persistSkills(ctx, run.rc.ThreadID, s.Skills)
			logger.FromContext(ctx).Info("playbook matched from tool evidence, not the alert text: " + joinComma(added))
		}
	}
}
