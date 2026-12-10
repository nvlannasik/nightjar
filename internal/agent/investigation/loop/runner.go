package loop

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

// Deps is everything one Investigator needs. LLM and MCP are the RAW clients: New wraps them with the
// trace recorders itself. The wrap is idempotent, so a caller that wraps too still records each call once.
// Other LLM calls of the app (3e's proposal, reformat and postmortem calls) get an instrumented client
// the same way: wrap the raw client with trace.InstrumentLLM.
type Deps struct {
	LLM      llm.Client
	MCP      mcpclient.Tools
	Memory   *memory.Conversation
	Skills   *skills.Registry
	Recorder *trace.Recorder // nil = tracing off
	Usage    *usage.Store    // nil = no usage rows
	Budget   budget.Budget
	Clusters cluster.Registry
	Config   config.Config
	Now      func() time.Time // nil = time.Now
	// ThreadClusterFallback is asked for a thread's cluster when memory has none (TS read the incident
	// row, past the conversation's TTL). ok=false or nil = memory only.
	ThreadClusterFallback func(ctx context.Context, threadID string) (cluster string, ok bool)
}

// DelegateRunner is the delegation seam: the delegate tool and the parallel sub-investigations. New
// installs the real one (delegates.go) exactly when SUBAGENT_ENABLED is on; with none installed the
// tool is never offered, and a model that calls it anyway gets a refusal in its place so the tool_use
// is still answered.
type DelegateRunner interface {
	// Offer returns tools with the delegate tool added when this run is offered delegation.
	Offer(tools []wire.ToolDefinition, depth, maxToolRounds int) []wire.ToolDefinition
	// Run runs the delegate calls and answers every one. It caps the fan-out itself and answers the
	// overflow with refusals; sawLogLines is whether a delegate's log call returned lines.
	Run(ctx context.Context, rc *RunCtx, calls []wire.ContentBlock) (results []wire.ContentBlock, sawLogLines bool)
}

// Investigator runs investigations: the agentic loop (`InvestigationRunner` + `investigate()` in TS).
type Investigator struct {
	d         Deps
	threads   *skills.Threads
	memos     *memoTable
	system    string
	delegates DelegateRunner
	testGuard func(raw string) // test seam: runs inside guard
	testRound func()           // test seam: runs at the top of a tool round, outside every per-call recover
}

// New wires the loop. It validates the context budget against the system prompt alone (the only
// overhead known before MCP has connected) and fails with the TS text; Init repeats the check once
// the tool list is known.
func New(d Deps) (*Investigator, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Recorder == nil {
		d.Recorder = trace.New(nil, "prod", "")
	}
	system := prompts.Static(d.Config.Subagents.Enabled)
	if err := d.Budget.Validate(budget.EstimateTokens(system)); err != nil {
		return nil, err
	}
	// The deadline is checked between iterations, so a run overruns it by one in-flight call: that call
	// must be able to finish, i.e. the backend's own timeout has to be the shorter.
	if t := d.Config.LLM.SQS.Timeout; t > 0 && d.Config.InvestigationTimeout > 0 && d.Config.InvestigationTimeout <= t {
		slog.Warn("INVESTIGATION_TIMEOUT_SECONDS does not exceed SQS_LLM_TIMEOUT_SECONDS: a run can be cut inside one LLM call",
			"investigation", d.Config.InvestigationTimeout, "llm", t)
	}
	d.LLM = trace.InstrumentLLM(d.LLM, d.Recorder)
	d.MCP = trace.InstrumentMCP(d.MCP, d.Recorder)
	i := &Investigator{d: d, threads: skills.NewThreads(), memos: newMemoTable(), system: system}
	if d.Config.Subagents.Enabled {
		i.delegates = &delegation{i: i, cfg: d.Config.Subagents}
	}
	return i, nil
}

// Init is the second budget check, with the tool schemas counted (TS initialize()). It lists the
// tools and fails with the TS text when the window cannot hold prompt, tools and reserve. Call it once
// after the MCP client has connected; Investigate does not repeat it.
func (i *Investigator) Init(ctx context.Context) error {
	tools, err := i.d.MCP.ListTools(ctx)
	if err != nil {
		return fmt.Errorf("list tools: %w", err)
	}
	if err := i.d.Budget.Validate(budget.Overhead(i.system, tools)); err != nil {
		return err
	}
	logger.FromContext(ctx).Info(fmt.Sprintf("[context] budget: %d token window, %d reserved for output", i.d.Budget.ContextTokens, i.d.Budget.ReserveTokens))
	return nil
}

// SetDelegates replaces the delegation New installed (tests). Call before the first Investigate.
func (i *Investigator) SetDelegates(r DelegateRunner) { i.delegates = r }

// host is the GateHost over this investigator: history and appends go to thread memory, the recorder
// is read live and never nil.
type host struct{ i *Investigator }

func (h host) History(ctx context.Context, th string) ([]wire.Message, error) {
	return h.i.d.Memory.Get(ctx, th)
}

func (h host) Append(ctx context.Context, th string, m wire.Message) error {
	return h.i.d.Memory.Append(ctx, th, m)
}

func (h host) SkillNames() []string {
	var out []string
	for _, s := range h.i.d.Skills.All() {
		out = append(out, s.Name)
	}
	return out
}

func (h host) Trace() GateRecorder { return h.i.d.Recorder }

// runEnv is one run's fixed facts plus the unfiltered tool list (the write-tool check needs the
// definitions the model was never shown).
type runEnv struct {
	rc        *RunCtx
	s         *RunState
	all       []wire.ToolDefinition
	toolNames []string
}

func (r *runEnv) gate(ctx context.Context, rec GateRecorder, name, outcome, detail string, extra map[string]any) {
	rec.Gate(ctx, r.rc.ThreadID, name, outcome, detail, extra)
}

const (
	deadlineApology  = "⚠️ Investigation exceeded its time budget. Please review the partial findings above and try a more specific query."
	exhaustedApology = "⚠️ Investigation ran out of steps before the model wrote a conclusion. Nothing was lost — re-run it, or ask about one specific symptom to narrow the search."
)

// heldOr is the RCA a gate is holding, with its unsafe-advice footer — bare, the advice would leave —
// else the apology.
func heldOr(s *RunState, apology string) string {
	if s.GroundingHeld != nil {
		return *s.GroundingHeld
	}
	if s.AdviceFallback != nil {
		return *s.AdviceFallback
	}
	return apology
}

// pastDeadline handles the wall-clock ceiling at the top of an iteration. The third ceiling ends in an
// answer, never an apology: one tool-free turn on the evidence gathered (overrunning by one call is
// already the documented behaviour). ToolsDisabled doubles as the guard against taking that turn twice,
// so a model that spends it asking for more tools gets the apology. exit means the run ends with text.
func (i *Investigator) pastDeadline(ctx context.Context, run *runEnv) (text string, exit bool, err error) {
	rc, s := run.rc, run.s
	log := logger.FromContext(ctx)
	overBy := rc.Deadline.Sub(rc.StartedAt).Milliseconds()
	notice := ForcedFinalAnswer(ForcedState{ToolRounds: s.ToolRounds, MaxToolRounds: rc.MaxToolRounds, Iterations: s.Iterations,
		MaxIterations: rc.MaxIterations, Depth: rc.Depth, OutOfTime: true})
	if notice != "" && !s.ToolsDisabled && s.ToolRounds > 0 {
		s.ToolsDisabled = true
		if err := i.appendBlocks(ctx, rc.ThreadID, "user", []wire.ContentBlock{{Type: "text", Text: notice}}); err != nil {
			return "", false, err
		}
		log.Warn(fmt.Sprintf("Investigation exceeded its %dms budget after %d LLM calls and %d tool rounds — forcing a final answer from the evidence gathered", overBy, s.Iterations, s.ToolRounds))
		run.gate(ctx, i.d.Recorder, "deadline", "forced", "", nil)
		return "", false, nil
	}
	state := "not reachable"
	if s.ToolsDisabled {
		state = "already spent"
	}
	log.Warn(fmt.Sprintf("Investigation exceeded its %dms budget after %d LLM calls (tool rounds: %d, answer turn %s)", overBy, s.Iterations, s.ToolRounds, state))
	run.gate(ctx, i.d.Recorder, "deadline", "apology", "", nil)
	return heldOr(s, deadlineApology), true, nil
}

// loop is `InvestigationRunner.runInSpan`'s while-loop. Every exit goes through FinalizeAnswer.
func (i *Investigator) loop(ctx context.Context, run *runEnv) (string, error) {
	rc, s := run.rc, run.s
	finalize := func(text string) string { return FinalizeAnswer(ctx, rc, s, i.d.Recorder, text) }

	for s.Iterations < rc.MaxIterations {
		if i.d.Now().After(rc.Deadline) {
			text, exit, err := i.pastDeadline(ctx, run)
			if err != nil {
				return "", err
			}
			if exit {
				return finalize(text), nil
			}
		}
		s.Iterations++
		answer, done, err := i.turn(ctx, run)
		if err != nil {
			return "", err
		}
		if done {
			return finalize(answer), nil
		}
	}

	// Residual only: ForcedFinalAnswer spends the second-to-last round disabling tools, so reaching
	// here means the model answered that turn with another tool_use instead of prose.
	logger.FromContext(ctx).Warn(fmt.Sprintf("Investigation hit max iterations (%d) — model kept calling tools on its final, tool-free turn", rc.MaxIterations))
	run.gate(ctx, i.d.Recorder, "iteration-ceiling", "exhausted", "", nil)
	return finalize(heldOr(s, exhaustedApology)), nil
}

// turn is one LLM call and what it asks for: an answer (settled by the gates, which may buy another
// round) or a round of tool calls.
func (i *Investigator) turn(ctx context.Context, run *runEnv) (answer string, done bool, err error) {
	resp, err := i.llmRound(ctx, run)
	if err != nil {
		return "", false, err
	}
	switch resp.StopReason {
	case "end_turn", "max_tokens":
		return SettleAnswer(ctx, host{i}, run.rc, run.s, resp)
	case "tool_use":
		return "", false, i.toolRound(ctx, run, resp.Content)
	}
	return "", false, nil
}

// llmRound is one LLM call: assemble, send, record usage, and put the reply in thread memory.
func (i *Investigator) llmRound(ctx context.Context, run *runEnv) (llm.Response, error) {
	rc, s := run.rc, run.s
	log := logger.FromContext(ctx)
	hist, err := i.d.Memory.Get(ctx, rc.ThreadID)
	if err != nil {
		return llm.Response{}, err
	}
	tools := rc.Tools
	if s.ToolsDisabled {
		tools = []wire.ToolDefinition{}
	}
	as := budget.AssembleRequest(hist, rc.SystemPrompt, tools, s.Skills, i.d.Budget)
	log.Debug(fmt.Sprintf("LLM call #%d (history: %d messages, -%d over budget, ~%d tokens, skills: %v, dropped: %v)",
		s.Iterations, len(as.Messages), as.MessagesDropped, as.EstimatedTokens, as.SkillsUsed, as.SkillsDropped))
	if len(as.SkillsDropped) > 0 {
		log.Warn(fmt.Sprintf("context budget dropped skills: %v", as.SkillsDropped))
	}
	// The floor: the first and the latest message are pinned, so one enormous tool result can put the
	// request over the window with nothing left to drop. Say so and send it anyway.
	if avail := i.d.Budget.ContextTokens - i.d.Budget.ReserveTokens; as.EstimatedTokens > avail {
		log.Warn(fmt.Sprintf("context over budget: ~%d tokens vs %d available — pinned messages alone exceed the window, sending anyway", as.EstimatedTokens, avail))
	}

	i.d.Recorder.Skills(rc.ThreadID, as.SkillsUsed)
	start := i.d.Now()
	resp, err := i.d.LLM.Chat(ctx, as.Messages, tools, as.SystemPrompt)
	if err != nil {
		// The one hop that leaves this process: say which call failed.
		log.Error(fmt.Sprintf("LLM call #%d failed after %dms: %v", s.Iterations, i.d.Now().Sub(start).Milliseconds(), err))
		return llm.Response{}, err
	}
	s.LastResponse = &resp
	log.Debug(fmt.Sprintf("LLM #%d content: %d block(s), stop=%s", s.Iterations, len(resp.Content), resp.StopReason))

	if resp.Usage != nil {
		s.TotalUsage = AddUsage(s.TotalUsage, *resp.Usage)
		if i.d.Usage != nil {
			go i.d.Usage.Record(ctx, usage.Row{ThreadTs: rc.ThreadID, Backend: resp.Backend, Route: resp.Route, Model: resp.Model, Usage: *resp.Usage})
		}
	}
	// Scrubbed of any [system note] the model wrote itself; only memory — the reply this turn returns
	// goes through finalize, which scrubs and logs it for Slack. The raw text, [OFFER] included,
	// stays in memory: the proposal step reads it from there.
	blocks, _ := guards.HistoryContent(resp.Content)
	if err := i.appendBlocks(ctx, rc.ThreadID, "assistant", blocks); err != nil {
		return llm.Response{}, err
	}
	return resp, nil
}

// appendClosing appends the message that completes a tool_use/tool_result pair. It must not die with a
// cancelled run: the assistant's tool_use is already stored, and a Valkey-backed memory refuses a
// cancelled ctx, which would leave the thread 400ing on every later turn. Bounded, and detached.
func (i *Investigator) appendClosing(ctx context.Context, thread string, blocks []wire.ContentBlock) error {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return i.appendBlocks(wctx, thread, "user", blocks)
}

func (i *Investigator) appendBlocks(ctx context.Context, thread, role string, blocks []wire.ContentBlock) error {
	if blocks == nil {
		blocks = []wire.ContentBlock{}
	}
	return i.d.Memory.Append(ctx, thread, wire.Message{Role: role, Content: wire.Content{Blocks: blocks}})
}
