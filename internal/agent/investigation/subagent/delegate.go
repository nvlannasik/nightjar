// Package subagent is the pure half of delegation: the tool, its marker, the deadline and thread-id
// arithmetic, who is offered it, the fan-out cap and the deterministic multi-subject hint. The loop
// wires it (loop/delegates.go); nothing here imports the loop.
//
// SUBAGENT_ENABLED off means the tool is never registered — not registered and refused: the tools
// array is a cached block and counts against the context budget, so a present-but-unusable tool would
// leave the flag's OFF side something other than the baseline it exists to be.
package subagent

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// DelegateTool is the virtual tool a lead investigation calls to hand one hypothesis to a delegate.
const DelegateTool = "delegate_investigation"

// NoToolBudget is maxToolRounds = Infinity (the loop's constant of the same value is pinned equal).
const NoToolBudget = math.MaxInt

// ChildDeadlineReserve is taken off the parent's deadline to get the child's: the parent still has to
// read what the delegates found and compose an answer.
const ChildDeadlineReserve = 60 * time.Second

// ChildDeadline is the absolute deadline a delegate runs to.
func ChildDeadline(parent time.Time) time.Time { return parent.Add(-ChildDeadlineReserve) }

// SubThreadID is prefixed with the parent's id, so grepping the Slack thread id finds every child
// across the agent log, the llm-worker log and the thread itself.
func SubThreadID(thread string, n int) string { return fmt.Sprintf("%s/sub-%d", thread, n) }

// DelegateMarker is the response-mode marker of a delegate, a new entry point: without one the model
// defaults to the RCA format, the wrong shape for a reader that is the lead investigation.
const DelegateMarker = "[DELEGATED SUB-INVESTIGATION — you are one of several investigators working a single incident " +
	"in parallel. Investigate ONLY the hypothesis below; the lead investigation covers everything " +
	"else. Do NOT use the RCA incident format — your reader is the lead investigation, not a human " +
	"in Slack. Open with SUPPORTED, CONTRADICTED or UNPROVEN, then the evidence behind that verdict. " +
	"Every claim names the tool that produced it and quotes the line it rests on. A negative result " +
	"is still a result: \"no OOMKilled events in the last hour\" is worth reporting.]"

// DelegateToolDef is the tool definition the lead is offered.
func DelegateToolDef(cfg config.Subagents) wire.ToolDefinition {
	return wire.ToolDefinition{
		Name: DelegateTool,
		Description: "Investigate ONE hypothesis in a separate context and return its findings. Use this only " +
			"when the incident has several genuinely different candidate causes that each need their own " +
			"multi-step investigation (\"the 14:02 rollout regressed it\", \"the node is out of memory\", " +
			"\"an upstream dependency is failing\"). Issue them in the SAME turn — up to " +
			fmt.Sprintf("%d", cfg.MaxFanout) + " run in parallel. To fetch one piece of data, call the data tool directly; " +
			"this is not a shortcut for that. State the hypothesis as a claim to test rather than a topic, " +
			"and name the namespace and workload: the delegate starts from an empty context and sees " +
			"nothing of this thread. It cannot delegate further. It returns prose whose claims cite the " +
			"tool behind them — a claim that cites nothing is unverified, so say so rather than repeating " +
			"it as fact.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"hypothesis":{"type":"string","description":` +
			`"The claim to test, with the namespace and workload named. Example: \"the 5xx spike in namespace ` + "`payments`" +
			` began with the 14:02 rollout of deployment ` + "`api-gateway`" + `\"."}},"required":["hypothesis"]}`),
	}
}

// OffersDelegation: depth 0 and an infinite tool budget. A finite budget is conversation mode, where
// one delegate would spend half the rounds the whole question gets plus the reserve off its clock; the
// depth clause is the nesting policy (a delegate never delegates), stated independently of the budget.
func OffersDelegation(depth, maxToolRounds int) bool {
	return depth == 0 && maxToolRounds == NoToolBudget
}

// WithoutWrites is the tools a run may call on its own: SECURITY, [WRITE] tools never enter the agentic loop,
// they are reachable only through the proposal dry-run and the human-approved execution path. The loop and the
// dashboard's context page both read their tool list through it. A fresh slice; the input is untouched.
func WithoutWrites(tools []wire.ToolDefinition) []wire.ToolDefinition {
	return slices.DeleteFunc(slices.Clone(tools), func(t wire.ToolDefinition) bool { return strings.HasPrefix(t.Description, "[WRITE]") })
}

// WithDelegateTool adds the tool when delegation is on and this run is offered it; otherwise it returns
// the tools untouched. Always a fresh slice when it adds.
func WithDelegateTool(tools []wire.ToolDefinition, cfg config.Subagents, depth, maxToolRounds int) []wire.ToolDefinition {
	if !cfg.Enabled || !OffersDelegation(depth, maxToolRounds) {
		return tools
	}
	out := make([]wire.ToolDefinition, 0, len(tools)+1)
	return append(append(out, tools...), DelegateToolDef(cfg))
}

// CapFanout splits the calls at the cap. Those past it are refused with a synthesized tool_result
// each, never dropped: an unanswered tool_use is a 400, not a smaller request.
func CapFanout(calls []wire.ContentBlock, maxFanout int) (run, refusals []wire.ContentBlock) {
	maxFanout = max(maxFanout, 0)
	if len(calls) <= maxFanout {
		return calls, nil
	}
	for _, c := range calls[maxFanout:] {
		refusals = append(refusals, wire.ContentBlock{Type: "tool_result", ToolUseID: c.ID, Content: fmt.Sprintf(
			"Error: at most %d hypotheses may be delegated per turn and this turn is already at that limit — this one did not run. Fold it into your own investigation, or drop it.", maxFanout)})
	}
	return calls[:maxFanout], refusals
}

// HypothesisOf is String(input.hypothesis ?? "").trim() — a missing or blank one reads as empty, not
// as "undefined". Non-strings stringify as JS would for the cases a model produces.
func HypothesisOf(call wire.ContentBlock) string {
	switch v := call.Input["hypothesis"].(type) {
	case nil:
		return ""
	case string:
		return jsstr.Trim(v)
	case float64:
		return jsstr.NumberString(v)
	case bool:
		return strconv.FormatBool(v)
	case []any:
		return "[object Array]" // shortcut: JS joins the elements; nobody sends an array here
	default:
		return "[object Object]"
	}
}

// Subjects is what one alert group names: the label key and its distinct values.
type Subjects struct {
	Key    string
	Values []string
}

// DelegationHint is the deterministic half of delegation: a rule firing for two services IS two
// candidate causes, so the loop names the condition instead of hoping the model recognises it. It is
// "" whenever delegation is not on the table, which keeps the alert message untouched with the flag off.
func DelegationHint(s *Subjects, cfg config.Subagents) string {
	if !cfg.Enabled || s == nil || len(s.Values) < 2 {
		return ""
	}
	named := s.Values[:min(len(s.Values), max(cfg.MaxFanout, 0))]
	quoted := make([]string, len(named))
	for n, v := range named {
		quoted[n] = "`" + v + "`"
	}
	more := ""
	if spare := len(s.Values) - len(named); spare > 0 {
		more = fmt.Sprintf(" and %d more", spare)
	}
	return fmt.Sprintf("\n[MULTI-SUBJECT ALERT GROUP — one rule fired for %d different %ss: %s%s. They may share one root "+
		"cause or be separate problems that tripped the same threshold, and deciding which is this "+
		"investigation's job — do not assume either. Issue one `delegate_investigation` per "+
		"%s in your FIRST turn (%d, in parallel), each testing whether that "+
		"%s's failure originates in itself or arrives from something it depends on. Then "+
		"state in your RCA whether this is one cascade or separate incidents, and name the evidence "+
		"that decided it. If `delegate_investigation` is not in your tool list, investigate them "+
		"yourself and answer that same question.]",
		len(s.Values), s.Key, strings.Join(quoted, ", "), more, s.Key, len(named), s.Key)
}
