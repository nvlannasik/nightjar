package replay

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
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
	Where   string
}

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
	if err == nil {
		inv, err = newInvestigator(cfg, rl, rm, rec)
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
	rec.Drain()
	res = Result{Outcome: OutcomeCompleted, Answer: answer, Gates: out.gates()}
	var d *Diverged
	switch where := cmp.Or(rl.DivergedAt(), rm.DivergedAt()); {
	case where != "":
		res.Outcome, res.Where = OutcomeDiverged, where
	case errors.As(err, &d):
		res.Outcome, res.Where = OutcomeDiverged, d.Where
	case err != nil:
		res.Outcome, res.Where = OutcomeCrashed, err.Error()
	default:
		if unused := cmp.Or(rl.Unserved(), rm.Unserved()); unused != "" {
			res.Outcome, res.Where = OutcomeDiverged, unused
		}
	}
	return res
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
func newInvestigator(cfg config.Config, l llm.Client, m mcpclient.Tools, rec *trace.Recorder) (*loop.Investigator, error) {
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
	return loop.New(loop.Deps{LLM: l, MCP: m, Memory: memory.New(nil), Skills: reg, Recorder: rec,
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
