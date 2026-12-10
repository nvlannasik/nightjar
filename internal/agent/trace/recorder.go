package trace

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

const (
	// MaxResultChars caps one tool result, in UTF-16 units like TS `.length`.
	MaxResultChars = 512 * 1024
	// MaxOpenRuns bounds open runs. Finish closes a run in a defer; this only bounds a leak.
	MaxOpenRuns = 200
	// detailMax is the gate detail cap, in UTF-16 units.
	detailMax = 500
	// writeTimeout bounds Finish: a stuck Postgres must not hold the investigation.
	writeTimeout = 10 * time.Second
)

// Sink receives a finished run. Store is the real one.
type Sink interface {
	Insert(ctx context.Context, rows []Row) error
}

type run struct {
	id           string
	events       []Row
	skills       []string
	pendingNudge string
}

// Recorder buffers one run per thread id and writes it once in Finish. A delegate is its own run
// under `<thread>/sub-N`. Every method is safe for concurrent use. Thread ids are explicit
// parameters here; the instrumentation wrappers take them from the context's correlation id
// (logger.CorrelationID), which is the Slack thread id. Nothing here fails the caller: a lost
// trace is a warning.
type Recorder struct {
	sink        Sink
	source, sha string
	mu          sync.Mutex
	wg          sync.WaitGroup
	runs        map[string]*run
	order       []string // open runs, oldest first
}

// New returns a recorder; a nil sink disables it (every method is a no-op, gates still emit their span event).
func New(sink Sink, source, sha string) *Recorder {
	return &Recorder{sink: sink, source: source, sha: sha, runs: map[string]*run{}}
}

// Enabled reports whether events are recorded at all.
func (r *Recorder) Enabled() bool { return r != nil && r.sink != nil }

// Source is prod | bench | replay.
func (r *Recorder) Source() string { return r.source }

func ptr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Start opens the run for thread with `start` as its first event's payload (plus source and sha).
// A previous run still open on the thread is flushed rather than merged (two runs under one id would
// replay as one), and the oldest runs go when MaxOpenRuns is reached. Check and install happen under
// one lock; the evicted runs are written in the background, so Start never waits on the database.
func (r *Recorder) Start(thread string, start map[string]any) {
	if !r.Enabled() {
		return
	}
	p := map[string]any{"source": r.source, "sha": r.sha}
	for k, v := range start {
		if k != "source" && k != "sha" {
			p[k] = v
		}
	}
	type evicted struct {
		thread string
		rows   []Row
	}
	var out []evicted
	r.mu.Lock()
	if old := r.runs[thread]; old != nil {
		out = append(out, evicted{thread, r.closeLocked(thread, old)})
	}
	for len(r.order) >= MaxOpenRuns {
		th := r.order[0]
		out = append(out, evicted{th, r.closeLocked(th, r.runs[th])})
	}
	rn := &run{id: uuid.NewString()}
	r.runs[thread] = rn
	r.order = append(r.order, thread)
	r.pushLocked(thread, rn, "start", nil, nil, p)
	r.mu.Unlock()
	for _, e := range out {
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			r.write(context.Background(), e.thread, e.rows)
		}()
	}
}

// Drain waits for background writes: evicted runs, and gates that arrive after Finish (shutdown, tests).
func (r *Recorder) Drain() {
	if r != nil {
		r.wg.Wait()
	}
}

// closeLocked removes the run and returns its events, an outstanding nudge resolved as accepted.
func (r *Recorder) closeLocked(thread string, rn *run) []Row {
	delete(r.runs, thread)
	r.order = slices.DeleteFunc(r.order, func(s string) bool { return s == thread })
	if pn := rn.pendingNudge; pn != "" {
		r.pushLocked(thread, rn, "gate", &pn, ptrS(string(NudgeAccepted)), map[string]any{"detail": "", "source": r.source})
	}
	return rn.events
}

// Skills sets the playbooks the NEXT LLM event carries; the loop calls it right before Chat.
func (r *Recorder) Skills(thread string, names []string) {
	if !r.Enabled() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if rn := r.runs[thread]; rn != nil {
		rn.skills = slices.Clone(names)
	}
}

// LLM records one chat call; ms is the whole call as the loop waited for it, router failover included.
func (r *Recorder) LLM(thread string, resp llm.Response, ms int64) {
	content := resp.Content
	if content == nil {
		content = []wire.ContentBlock{}
	}
	r.push(thread, "llm", ptr(resp.Backend), nil, map[string]any{
		"content": content, "stopReason": resp.StopReason, "usage": resp.Usage,
		"route": ptr(resp.Route), "model": ptr(resp.Model), "skills": r.skillsOf(thread), "ms": ms,
	})
}

func (r *Recorder) skillsOf(thread string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rn := r.runs[thread]; rn != nil && rn.skills != nil {
		return slices.Clone(rn.skills)
	}
	return []string{}
}

// Tool records one tool call: the RAW result, before the injection guard and compaction see it.
func (r *Recorder) Tool(thread, name string, input map[string]any, result string, err error, ms int64) {
	if input == nil {
		input = map[string]any{}
	}
	if err != nil {
		r.push(thread, "tool", &name, nil, map[string]any{"input": input, "error": err.Error(), "ms": ms})
		return
	}
	truncated := jsstr.Len16(result) > MaxResultChars
	if truncated {
		result = jsstr.Cut16(result, MaxResultChars)
	}
	r.push(thread, "tool", &name, nil, map[string]any{"input": input, "result": result, "truncated": truncated, "ms": ms})
}

// Gate records a gate decision. ctx only carries the active span: the gate also lands there as an
// event (name and outcome, never the detail), whether or not the recorder is enabled.
func (r *Recorder) Gate(ctx context.Context, thread, name, outcome, detail string, extra map[string]any) {
	gateEvent(ctx, name, outcome)
	if !r.Enabled() {
		return
	}
	if !IsGate(name) {
		logger.FromContext(ctx).Error("trace: gate name is not in GateNames", "gate", name)
	}
	p := map[string]any{}
	for k, v := range extra {
		p[k] = v
	}
	p["detail"] = jsstr.Cut16(detail, detailMax)
	p["source"] = r.source
	// Lookup and push under one lock: a Finish in between would leave the row on a dead run.
	r.mu.Lock()
	if rn := r.runs[thread]; rn != nil {
		if outcome == "nudge" {
			// The retry of the first nudge is the answer the second one interrupted: it was used.
			if pn := rn.pendingNudge; pn != "" {
				r.pushLocked(thread, rn, "gate", &pn, ptrS(string(NudgeAccepted)), map[string]any{"detail": "", "source": r.source})
			}
			rn.pendingNudge = name
		}
		r.pushLocked(thread, rn, "gate", &name, &outcome, p)
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	// After the run was flushed (the app posts the RCA later): a row of its own, no run id. Written in
	// the background, as TS did (fire and forget): the caller is the Slack post. Drain waits for it.
	p["run"] = nil
	rows := []Row{{ThreadTs: thread, Kind: "gate", Name: &name, Outcome: &outcome, Payload: normalize(p)}}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.write(ctx, thread, rows)
	}()
}

func ptrS(s string) *string { return &s }

// ResolveNudge closes the outstanding nudge, if any, with the retry's fate.
func (r *Recorder) ResolveNudge(thread string, res NudgeResolution) {
	if !r.Enabled() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rn := r.runs[thread]
	if rn == nil || rn.pendingNudge == "" {
		return
	}
	name := rn.pendingNudge
	rn.pendingNudge = ""
	r.pushLocked(thread, rn, "gate", &name, ptrS(string(res)), map[string]any{"detail": "", "source": r.source})
}

// End records the run's last event; an outstanding nudge resolves as accepted first.
func (r *Recorder) End(thread string, payload map[string]any) {
	r.ResolveNudge(thread, NudgeAccepted)
	r.push(thread, "end", nil, nil, payload)
}

// Finish writes the run once and forgets it; a second call finds nothing. The write is detached from
// ctx's cancellation (a cancelled investigation still leaves its trace) but bounded, and a failure is
// logged, never returned.
func (r *Recorder) Finish(ctx context.Context, thread string) {
	if !r.Enabled() {
		return
	}
	r.mu.Lock()
	rn := r.runs[thread]
	if rn == nil {
		r.mu.Unlock()
		return
	}
	events := r.closeLocked(thread, rn)
	r.mu.Unlock()
	r.write(ctx, thread, events)
}

func (r *Recorder) write(ctx context.Context, thread string, rows []Row) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := r.sink.Insert(wctx, rows); err != nil {
		logger.FromContext(ctx).Warn("trace: run not written (trace lost, investigation unaffected)", "thread", thread, "err", err)
	}
}

// push appends an event to the thread's run; no open run, no event.
func (r *Recorder) push(thread, kind string, name, outcome *string, payload map[string]any) {
	if !r.Enabled() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if rn := r.runs[thread]; rn != nil {
		r.pushLocked(thread, rn, kind, name, outcome, payload)
	}
}

func (r *Recorder) pushLocked(thread string, rn *run, kind string, name, outcome *string, payload map[string]any) {
	p := normalize(payload)
	p["run"] = rn.id
	rn.events = append(rn.events, Row{ThreadTs: thread, Seq: len(rn.events), Kind: kind, Name: name, Outcome: outcome, Payload: p})
}
