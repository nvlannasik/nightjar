package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Phases a recorded run belongs to.
const (
	PhaseInvestigate = "investigate"
	PhaseProposal    = "proposal"
)

// Diverged is the replayed harness asking for something the recording does not have: the signal,
// not a bug.
type Diverged struct{ Where string }

func (d *Diverged) Error() string { return "diverged: " + d.Where }

// phases maps run id → phase, read from each run's start event.
func phases(t Trace) map[string]string {
	out := map[string]string{}
	for _, e := range t.Events {
		if e.Kind == "start" {
			out[e.str("run")] = phaseOf(e.str("phase"))
		}
	}
	return out
}

func phaseOf(p string) string {
	if p == PhaseProposal {
		return PhaseProposal
	}
	return PhaseInvestigate
}

// ReplayLLM is the model, played back. One queue per phase and thread: delegates run in parallel
// under their own `<thread>/sub-N` correlation id, and the proposal's call lives on the parent thread
// after its investigation ended, so neither can be told apart by order alone.
type ReplayLLM struct {
	mu         sync.Mutex
	phase      string
	divergedAt string
	queues     map[string][]llm.Response
	served     map[string]int
}

// NewReplayLLM queues every recorded llm event of t.
func NewReplayLLM(t Trace) (*ReplayLLM, error) {
	r := &ReplayLLM{phase: PhaseInvestigate, queues: map[string][]llm.Response{}, served: map[string]int{}}
	of := phases(t)
	for _, e := range t.Events {
		if e.Kind != "llm" {
			continue
		}
		var w wire.Response
		if err := errors.Join(e.decode("content", &w.Content), e.decode("stopReason", &w.StopReason), e.decode("usage", &w.Usage)); err != nil {
			return nil, fmt.Errorf("llm event %d on %s: %w", e.Seq, e.ThreadTs, err)
		}
		k := phaseOf(of[e.str("run")]) + "|" + e.ThreadTs
		r.queues[k] = append(r.queues[k], llm.Response{Response: w})
	}
	return r, nil
}

// Chat serves the next recorded turn of the context's thread; past the recording it diverges.
func (r *ReplayLLM) Chat(ctx context.Context, _ []wire.Message, _ []wire.ToolDefinition, _ string) (llm.Response, error) {
	thread := logger.CorrelationID(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	k := r.phase + "|" + thread
	n := r.served[k]
	r.served[k] = n + 1
	q := r.queues[k]
	if n >= len(q) {
		if r.divergedAt == "" {
			r.divergedAt = fmt.Sprintf("LLM #%d on %s (%s) — the trace has %d", n+1, thread, r.phase, len(q))
		}
		return llm.Response{}, &Diverged{Where: r.divergedAt}
	}
	return q[n], nil
}

// SetPhase switches the queues the next calls read.
func (r *ReplayLLM) SetPhase(p string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.phase = p
}

// DivergedAt is where the first missing turn was asked for, "" for none.
func (r *ReplayLLM) DivergedAt() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.divergedAt
}

// Unserved is the first recorded turn of phase the run never asked for, "" for none: a run
// that stops early is a divergence too, not a pass.
func (r *ReplayLLM) Unserved(phase string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range keysOf(r.queues, phase) {
		if n := r.served[k]; n < len(r.queues[k]) {
			_, thread, _ := strings.Cut(k, "|")
			return fmt.Sprintf("recorded LLM #%d on %s (%s) never asked for", n+1, thread, phase)
		}
	}
	return ""
}

// keysOf is m's keys of one phase, sorted.
func keysOf[V any](m map[string]V, phase string) []string {
	var ks []string
	for k := range m {
		if strings.HasPrefix(k, phase+"|") {
			ks = append(ks, k)
		}
	}
	slices.Sort(ks)
	return ks
}

type recordedTool struct{ result, err *string }

// ReplayMCP is the cluster, played back. Results are matched by phase, thread and loop.ToolCallKey —
// the loop's own memo key, which ignores time-window parameters — and served in recorded order, the
// last one repeating: a guard may read the same pod list twice. An unrecorded call is NOT an error:
// the loop would turn it into an error result and carry on, hiding it. It is marked, answered with a
// "not recorded" text, and the run reports as diverged.
type ReplayMCP struct {
	mu         sync.Mutex
	phase      string
	divergedAt string
	tools      []wire.ToolDefinition
	results    map[string][]recordedTool
	served     map[string]int
	calls      []string // "phase|name {sorted args}", in call order
}

// NewReplayMCP indexes every recorded tool event of t; the tool list is the investigation start's.
func NewReplayMCP(t Trace) (*ReplayMCP, error) {
	m := &ReplayMCP{phase: PhaseInvestigate, results: map[string][]recordedTool{}, served: map[string]int{}}
	of := phases(t)
	started := false
	for _, e := range t.Events {
		switch {
		case e.Kind == "start" && e.ThreadTs == t.Thread && e.str("phase") != PhaseProposal && !started:
			started = true
			if err := e.decode("tools", &m.tools); err != nil {
				return nil, fmt.Errorf("start tools: %w", err)
			}
		case e.Kind == "tool":
			var in map[string]any
			var rec recordedTool
			if err := errors.Join(e.decode("input", &in), e.decode("result", &rec.result), e.decode("error", &rec.err)); err != nil {
				return nil, fmt.Errorf("tool event %d on %s: %w", e.Seq, e.ThreadTs, err)
			}
			k := phaseOf(of[e.str("run")]) + "|" + e.ThreadTs + "|" + loop.ToolCallKey(deref(e.Name), in)
			m.results[k] = append(m.results[k], rec)
		}
	}
	return m, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Connect, Close and Ping are no-ops: there is no server.
func (m *ReplayMCP) Connect(context.Context) error { return nil }

// Close is a no-op.
func (m *ReplayMCP) Close() error { return nil }

// Ping is a no-op.
func (m *ReplayMCP) Ping(context.Context) error { return nil }

// ListTools is the tool list the recorded investigation started with.
func (m *ReplayMCP) ListTools(context.Context) ([]wire.ToolDefinition, error) { return m.tools, nil }

// CallTool serves the recorded result of this call on the context's thread.
func (m *ReplayMCP) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	thread := logger.CorrelationID(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.phase + "|" + thread + "|" + loop.ToolCallKey(name, args)
	in, _ := json.Marshal(args)
	m.calls = append(m.calls, m.phase+"|"+name+" "+string(in))
	recorded := m.results[k]
	if len(recorded) == 0 {
		if m.divergedAt == "" {
			m.divergedAt = fmt.Sprintf("tool %s %s on %s (%s) was never recorded", name, in, thread, m.phase)
		}
		return "Error: not recorded in this trace (" + name + ")", nil
	}
	i := min(m.served[k], len(recorded)-1)
	m.served[k] = i + 1
	r := recorded[i]
	if r.err != nil {
		return "", errors.New(*r.err)
	}
	return deref(r.result), nil
}

// SetPhase switches the results the next calls read.
func (m *ReplayMCP) SetPhase(p string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.phase = p
}

// Calls is the ordered tool calls of phase, `name {args}` with the args' keys sorted, the unrecorded ones too.
func (m *ReplayMCP) Calls(phase string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range m.calls {
		if p, rest, _ := strings.Cut(c, "|"); p == phase {
			out = append(out, rest)
		}
	}
	return out
}

// DivergedAt is the first unrecorded call, "" for none.
func (m *ReplayMCP) DivergedAt() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.divergedAt
}

// Unserved is the first recorded tool call of phase the run made fewer times than recorded,
// "" for none. The recording holds only calls that reached the server, so each one is owed.
func (m *ReplayMCP) Unserved(phase string, skipDryRun bool) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range keysOf(m.results, phase) {
		if n := m.served[k]; n < len(m.results[k]) {
			if skipDryRun && (strings.Contains(k, `"dry_run":true`) || strings.Contains(k, `"dry_run":"true"`)) {
				continue
			}
			_, rest, _ := strings.Cut(k, "|")
			thread, call, _ := strings.Cut(rest, "|")
			name, in, _ := strings.Cut(call, "\x00")
			return fmt.Sprintf("recorded tool %s %s on %s (%s) never called (%d of %d)", name, in, thread, phase, n, len(m.results[k]))
		}
	}
	return ""
}
