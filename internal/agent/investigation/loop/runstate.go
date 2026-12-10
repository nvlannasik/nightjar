package loop

import (
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// VMTarget is a VM incident (agent/vm): the alert names a registered VM, not a Kubernetes workload.
// It runs with no cluster (no Kubernetes, no injected matcher) but is not "unlabelled": no cap.
type VMTarget struct {
	Host  string
	Units []string
}

// InvestigateOptions are one run's inputs. The last few exist for delegation: a delegate is the same
// loop run with a smaller budget, a borrowed deadline and no delegate tool of its own, because the
// guards that matter live in that loop and a copy of it is a copy of them that drifts.
type InvestigateOptions struct {
	// MaxToolRounds nil = unlimited (the alert path and an explicit investigation request).
	MaxToolRounds *int
	Trigger       string
	// Mode "" = alert, the strictest of the three, so an unconverted caller loses nothing.
	Mode RunMode
	// MaxIterations nil = MaxIterations.
	MaxIterations *int
	// Deadline is the absolute deadline; zero = now + the configured investigation timeout.
	Deadline time.Time
	// Route is the LLM workload class ("heavy" | "light") of this run; "" keeps the caller's (an enclosing
	// llm.WithRoute: a delegate shares its lead's escalation flag) or, with none, heavy.
	Route string
	// Depth is 0 for the lead investigation, 1 for a delegate. Only depth 0 is offered the delegate tool.
	Depth int
	// Namespace the alert labels name, quoted back in the placeholder refusal: telling the model to
	// "use the real namespace" was not enough, on 2026-09-22 it asked the human which one.
	Namespace string
	// Cluster (multi-cluster): nil = resolve it from the thread's binding; a pointer to "" = no
	// cluster (an unlabelled alert), no Kubernetes tools at all.
	Cluster *string
	VM      *VMTarget
	// Grounding is what CODE handed this run beside the tool results (the alert payload and the
	// change timeline). Given, an RCA is held to it before it leaves; empty, no gate. Never the
	// recall block: a past incident's root cause is how an invented name comes back.
	Grounding string
	// OnProgress is called once per tool round, before the tools run, fire-and-forget: a progress
	// update is not worth failing an investigation over. Only the alert path passes it.
	OnProgress func(round int, tools []string)
	// OnComplete delivers the Slack footer's metadata as a sink rather than a return value, so it
	// stays correct under concurrent investigations.
	OnComplete func(RunMeta)
}

// EffectiveMode is Mode, defaulting to alert.
func (o InvestigateOptions) EffectiveMode() RunMode {
	if o.Mode == "" {
		return ModeAlert
	}
	return o.Mode
}

// EffectiveMaxIterations is MaxIterations, defaulting to the package constant.
func (o InvestigateOptions) EffectiveMaxIterations() int {
	if o.MaxIterations == nil {
		return MaxIterations
	}
	return *o.MaxIterations
}

// EffectiveMaxToolRounds is MaxToolRounds, defaulting to NoToolBudget.
func (o InvestigateOptions) EffectiveMaxToolRounds() int {
	if o.MaxToolRounds == nil {
		return NoToolBudget
	}
	return *o.MaxToolRounds
}

// RunMeta is what the Slack footer reports. Every field is measured, never estimated.
type RunMeta struct {
	DurationMs int64
	// Rounds counts LLM calls, not tool rounds: the number that explains the latency.
	Rounds    int
	ToolCalls int
	// Backend, Model and Route are from the LAST response: on a failover, the backend that answered.
	Backend, Model, Route string
	// Descended is set when the heavy route was out of credit and a light backend answered.
	Descended string
}

// AddUsage sums two token usages.
func AddUsage(a, b wire.TokenUsage) wire.TokenUsage {
	return wire.TokenUsage{
		InputTokens:         a.InputTokens + b.InputTokens,
		OutputTokens:        a.OutputTokens + b.OutputTokens,
		CacheReadTokens:     a.CacheReadTokens + b.CacheReadTokens,
		CacheCreationTokens: a.CacheCreationTokens + b.CacheCreationTokens,
	}
}

// RunState is everything one investigation's loop mutates, in one object so the gates and the
// finalizer read the values the loop does at the moment they run, never a copy taken earlier. One per
// run: a delegate has its own, so parallel delegates share none of it.
type RunState struct {
	Iterations     int
	ToolRounds     int
	TotalToolCalls int
	ToolsDisabled  bool
	// ScopeNamespaces is set by the first tool round (conversation mode), in first-seen order (the
	// refusal text and the gate detail list it so); nil = not set yet, empty = set and the lock off.
	ScopeNamespaces []string
	// SawLogLines: any log tool returned content — see LogGapNotice.
	SawLogLines bool
	// Each nudge is spent once per investigation, never a loop.
	LogGapNudged       bool
	ImageGapNudged     bool // one hold slot serves every gate
	NoEvidenceNudged   bool
	RcaGapNudged       bool // an RCA that stopped before the template did
	ScopeDeclineNudged bool // an alert answered with the out-of-scope line
	GroundingNudged    bool // an RCA naming resources no tool result contained
	// GroundingHeld is the RCA the grounding nudge interrupted. Its own slot, not PreNudgeSummary: the
	// retry may be nudged again by another gate and this one has to survive that. The loop's two
	// apology exits return it too — a nudge must never cost the RCA.
	GroundingHeld *string
	AdviceNudged  bool // an RCA advising a never-action
	// AdviceHeld is the RCA the unsafe-advice nudge interrupted, raw; the apology exits return it WITH
	// its footer (AdviceFallback), never bare: bare, the advice would leave.
	AdviceHeld     *string
	AdviceFallback *string
	// HeldBy is WHICH gate is holding an answer, not merely that one is.
	HeldBy HeldBy
	// PreNudgeSummary is the answer the nudge interrupted and ToolRoundsAtNudge the round count when it
	// did, so a nudge that produces no new evidence cannot downgrade an answer already complete.
	PreNudgeSummary   string
	ToolRoundsAtNudge int
	TotalUsage        wire.TokenUsage
	// LastResponse is the response that ANSWERED, not the first one tried: on a failover the backend
	// that finally worked is the one the footer must name.
	LastResponse *llm.Response
	Skills       []*skills.Skill
}

// NewRunState is a fresh run's state, carrying the skills selected for its thread.
func NewRunState(loaded []*skills.Skill) *RunState {
	return &RunState{ToolRoundsAtNudge: -1, Skills: loaded}
}

// RunCtx is the run's fixed facts, computed once before the loop.
type RunCtx struct {
	ThreadID      string
	Mode          RunMode
	Depth         int
	MaxToolRounds int
	MaxIterations int
	Deadline      time.Time
	StartedAt     time.Time
	Now           func() time.Time // the run's clock (Deps.Now); nil = time.Now
	Tools         []wire.ToolDefinition
	SystemPrompt  string
	Opts          InvestigateOptions
}

func (rc *RunCtx) now() time.Time {
	if rc.Now != nil {
		return rc.Now()
	}
	return time.Now()
}
