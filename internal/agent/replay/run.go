package replay

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"github.com/nvlannasik/nightjar/prompts"
)

// Replay and score outcomes.
const (
	OutcomeCompleted = "completed"
	OutcomeDiverged  = "diverged"
	OutcomeCrashed   = "crashed"
	OutcomePassed    = "passed"
	OutcomeFailed    = "failed"
)

// Result is one replay. Gates are the replay's own decisions, `name:outcome`, in write order
// (delegates' included).
type Result struct {
	Outcome string
	Answer  string
	Gates   []string
	// Proposal is the proposal phase's outcome; nil = the trace had no proposal run, or it proposed nothing.
	Proposal *Proposal
	Where    string
	// InProposal: the divergence is the proposal phase's, the investigation having finished clean.
	InProposal bool
	// ProposalUnserved is the first recorded proposal-phase turn or call the run never asked for. It is
	// not a divergence by itself: a refusal stops before the dry-run a recorded card went on to make.
	ProposalUnserved string
	// ProposalUnservedReads is the same without the recorded dry-runs: the only calls a refusal may skip.
	ProposalUnservedReads string
	// ProposalCalls is the proposal phase's tool calls in order, `name {args}`.
	ProposalCalls []string
}

// Proposal is what the proposal phase ended in: a card's Action (DryRun "unrecorded" when it reached a
// dry-run the recording cannot answer), or a Refused reason.
type Proposal struct{ Action, DryRun, Refused string }

// unrecordedDryRun is TS replay's reading of a refusal that names a call nobody recorded.
var unrecordedDryRun = regexp.MustCompile(`^not recorded in this trace \(([\w-]+)\)$`)

// acceptAll is TS ACCEPT_ALL: without a database every card would replay as "no proposal".
type acceptAll struct{ remediation.RemediationStore }

func (acceptAll) PendingFor(context.Context, string) (int64, bool, error) { return 0, false, nil }
func (acceptAll) Propose(context.Context, *int64, string, map[string]any, string) (int64, remediation.ProposeResult) {
	return 1, remediation.ProposeStored
}

type noChecks struct{ remediation.CheckScheduler }

// sink keeps the replay's own rows.
type sink struct {
	mu   sync.Mutex
	rows []trace.Row
}

func (s *sink) Insert(_ context.Context, rows []trace.Row) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, rows...)
	return nil
}

// gates lists the replay's gate decisions per thread in a fixed order: the lead's, then each sub-N by N,
// each in write order. Each delegate's Finish inserts from its own goroutine, so the sink's insertion
// order across threads is not stable; within a thread it is (one Insert per run, in seq order).
func (s *sink) gates() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := slices.Clone(s.rows)
	slices.SortStableFunc(rows, func(a, b trace.Row) int { return cmp.Compare(subIndex(a.ThreadTs), subIndex(b.ThreadTs)) })
	out := []string{}
	for _, r := range rows {
		if r.Kind == "gate" {
			out = append(out, deref(r.Name)+":"+deref(r.Outcome))
		}
	}
	return out
}

// subIndex is N of a `<thread>/sub-N` id, 0 for the lead's own.
func subIndex(thread string) int {
	_, n, ok := strings.Cut(thread, "/sub-")
	if !ok {
		return 0
	}
	v, _ := strconv.Atoi(n)
	return v
}

// recordedOpts is the start event's opts.
type recordedOpts struct {
	Mode          string `json:"mode"`
	Trigger       string `json:"trigger"`
	Namespace     string `json:"namespace"`
	MaxToolRounds *int   `json:"maxToolRounds"`
	MaxIterations *int   `json:"maxIterations"`
}

// Replay plays c's investigation run back through a real Investigator, in gates mode, under cfg.
// cfg is the caller's, so a test can make the replay hermetic (the app passes config.Load()'s); only
// delegation is taken from the recording. A run starts from an empty thread: a follow-up mention's
// earlier turns are not restored, so a gate that reads the thread's history can decide differently
// than it did live (TS has the same limit). A run that asks for a turn or a call the recording does
// not have, or leaves a recorded one unasked, is diverged.
func Replay(ctx context.Context, c Case, cfg config.Config) (res Result) {
	rl, rm, start, err := fakes(c.Trace)
	if err != nil {
		return Result{Outcome: OutcomeCrashed, Where: err.Error()}
	}
	var o recordedOpts
	if err := start.decode("opts", &o); err != nil {
		return Result{Outcome: OutcomeCrashed, Where: "start opts: " + err.Error()}
	}
	err = delegateBudgets(c.Trace, &cfg.Subagents)
	out := &sink{}
	rec := trace.New(out, "replay", "replay")
	var inv *loop.Investigator
	mem := memory.New(nil)
	if err == nil {
		inv, err = newInvestigator(cfg, rl, rm, rec, mem)
	}
	if err != nil {
		return Result{Outcome: OutcomeCrashed, Where: err.Error()}
	}
	defer func() {
		if p := recover(); p != nil {
			rec.Drain()
			res = Result{Outcome: OutcomeCrashed, Gates: out.gates(), Where: fmt.Sprintf("panic: %v\n%s", p, debug.Stack())}
		}
	}()
	answer, err := inv.Investigate(ctx, c.Trace.Thread, start.str("issue"), loop.InvestigateOptions{Mode: loop.RunMode(o.Mode),
		Trigger: o.Trigger, Namespace: o.Namespace, MaxToolRounds: o.MaxToolRounds, MaxIterations: o.MaxIterations})
	var prop *Proposal
	proposed := false
	if err == nil && rl.DivergedAt() == "" && rm.DivergedAt() == "" {
		proposed = true
		prop, err = proposalPhase(ctx, c, cfg, rl, rm, rec, mem)
	}
	rec.Drain()
	res = Result{Outcome: OutcomeCompleted, Answer: answer, Gates: out.gates(), Proposal: prop}
	settle(&res, err, rl, rm, proposed)
	res.ProposalCalls = rm.Calls(PhaseProposal)
	return res
}

// settle decides how a replay ended. proposed: the proposal phase ran, so any divergence now is its own.
func settle(res *Result, err error, rl *ReplayLLM, rm *ReplayMCP, proposed bool) {
	var d *Diverged
	// A recorded investigation turn or call left unasked is the investigation's divergence, whatever the
	// proposal phase then did.
	unused := cmp.Or(rl.Unserved(PhaseInvestigate), rm.Unserved(PhaseInvestigate, false))
	switch where := cmp.Or(rl.DivergedAt(), rm.DivergedAt()); {
	case proposed && unused != "" && (where != "" || errors.As(err, &d)): // proposed: any divergence now is the proposal's
		res.Outcome, res.Where = OutcomeDiverged, unused
	case where != "":
		res.Outcome, res.Where, res.InProposal = OutcomeDiverged, where, proposed
	case errors.As(err, &d):
		res.Outcome, res.Where, res.InProposal = OutcomeDiverged, d.Where, proposed
	case err != nil:
		res.Outcome, res.Where = OutcomeCrashed, err.Error()
	default:
		if unused != "" {
			res.Outcome, res.Where = OutcomeDiverged, unused
		}
		res.ProposalUnserved = cmp.Or(rl.Unserved(PhaseProposal), rm.Unserved(PhaseProposal, false))
		res.ProposalUnservedReads = cmp.Or(rl.Unserved(PhaseProposal), rm.Unserved(PhaseProposal, true))
	}
}

// fakes builds the played-back model and cluster and finds the investigation's start event.
func fakes(t Trace) (*ReplayLLM, *ReplayMCP, Event, error) {
	i := slices.IndexFunc(t.Events, func(e Event) bool {
		return e.Kind == "start" && e.ThreadTs == t.Thread && e.str("phase") == PhaseInvestigate
	})
	if i < 0 {
		return nil, nil, Event{}, errors.New("trace has no investigation start")
	}
	rl, err := NewReplayLLM(t)
	if err != nil {
		return nil, nil, Event{}, err
	}
	rm, err := NewReplayMCP(t)
	if err != nil {
		return nil, nil, Event{}, err
	}
	return rl, rm, t.Events[i], nil
}

// newInvestigator wires an Investigator over raw clients the way the app does (New adds the trace
// instrumentation): embedded skills, in-process memory, the budget and clusters cfg resolves.
func newInvestigator(cfg config.Config, l llm.Client, m mcpclient.Tools, rec *trace.Recorder, mem *memory.Conversation) (*loop.Investigator, error) {
	reg, err := skills.Load(prompts.Skills())
	if err != nil {
		return nil, err
	}
	clusters, err := cluster.NewRegistry(cfg.MCP)
	if err != nil {
		return nil, err
	}
	routes, err := llm.RouterRegistry(cfg.LLM.Provider, os.Getenv)
	if err != nil {
		return nil, err
	}
	return loop.New(loop.Deps{LLM: l, MCP: m, Memory: mem, Skills: reg, Recorder: rec,
		Budget: budget.ResolveBudget(routes, cfg.LLM.Provider, cfg.LLM.MaxTokens), Clusters: clusters, Config: cfg})
}

// delegateBudgets applies the first recorded sub-run's budgets: local config is not production's.
// A recorded delegate also means production had delegation on, and the Go loop refuses a delegate
// call with the flag off where TS ran it, so a trace with delegates replays with it on.
func delegateBudgets(t Trace, s *config.Subagents) error {
	for _, e := range t.Events {
		if e.Kind != "start" || !isSub(e.ThreadTs) {
			continue
		}
		var o recordedOpts
		if err := e.decode("opts", &o); err != nil {
			return fmt.Errorf("sub-run opts: %w", err)
		}
		s.Enabled = true
		if o.MaxToolRounds != nil && *o.MaxToolRounds > 0 {
			s.ToolRounds = *o.MaxToolRounds
		}
		if o.MaxIterations != nil && *o.MaxIterations > 0 {
			s.MaxIterations = *o.MaxIterations
		}
		return nil
	}
	return nil
}

// proposalPhase runs the proposal the trace recorded after its investigation: the fakes switch to the
// proposal queues and (*Remediator).Propose is called from the recorded start's payload, incident 1, on
// the lead's thread (TS replay run.ts). nil, nil = the trace has no proposal run, or it proposed nothing.
func proposalPhase(ctx context.Context, c Case, cfg config.Config, rl *ReplayLLM, rm *ReplayMCP, rec *trace.Recorder, mem *memory.Conversation) (*Proposal, error) {
	i := slices.IndexFunc(c.Trace.Events, func(e Event) bool {
		return e.Kind == "start" && e.ThreadTs == c.Trace.Thread && e.str("phase") == PhaseProposal
	})
	if i < 0 {
		return nil, nil
	}
	start := c.Trace.Events[i]
	var o struct {
		UserRequested bool    `json:"userRequested"`
		Offer         *string `json:"offer"`
	}
	var labels map[string]string
	if err := errors.Join(start.decode("opts", &o), start.decode("labels", &labels)); err != nil {
		return nil, fmt.Errorf("proposal start: %w", err)
	}
	clusters, err := cluster.NewRegistry(cfg.MCP)
	if err != nil {
		return nil, err
	}
	rl.SetPhase(PhaseProposal)
	rm.SetPhase(PhaseProposal)
	r := remediation.New(remediation.Deps{Tools: rm, LLM: rl, Store: acceptAll{}, Checks: noChecks{}, Memory: mem, Trace: rec,
		Timeline: func(context.Context, string) *changes.ChangeTimeline { return nil }, Clusters: &clusters})
	out, err := r.Propose(logger.WithCorrelationID(ctx, c.Trace.Thread), ptr(int64(1)), labels, start.str("issue"),
		remediation.ProposeOptions{UserRequested: o.UserRequested, Offer: deref(o.Offer), Thread: c.Trace.Thread})
	switch v := out.(type) {
	case remediation.Card:
		return &Proposal{Action: v.Proposal.Action}, err
	case remediation.Refused:
		if m := unrecordedDryRun.FindStringSubmatch(v.Reason); m != nil {
			return &Proposal{Action: m[1], DryRun: "unrecorded"}, err
		}
		return &Proposal{Refused: v.Reason}, err
	}
	return nil, err
}

func ptr[T any](v T) *T { return &v }
