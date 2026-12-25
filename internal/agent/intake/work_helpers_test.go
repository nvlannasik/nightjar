package intake

import (
	"context"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// fakeRunner is the investigation: it records what the model was asked and answers from a script.
type fakeRunner struct {
	mu       sync.Mutex
	threads  []string
	messages []string
	opts     []loop.InvestigateOptions
	answer   string
	err      error
	meta     *loop.RunMeta
	rounds   [][]string                                           // OnProgress calls, in order
	do       func(ctx context.Context, o loop.InvestigateOptions) // runs after the progress, before the answer
}

func (f *fakeRunner) Investigate(ctx context.Context, thread, msg string, o loop.InvestigateOptions) (string, error) {
	f.mu.Lock()
	f.threads, f.messages, f.opts = append(f.threads, thread), append(f.messages, msg), append(f.opts, o)
	f.mu.Unlock()
	for i, tools := range f.rounds {
		if o.OnProgress != nil {
			o.OnProgress(i+1, tools)
		}
	}
	if f.do != nil {
		f.do(ctx, o)
	}
	if f.err != nil {
		return "", f.err
	}
	if f.meta != nil && o.OnComplete != nil {
		o.OnComplete(*f.meta)
	}
	return f.answer, nil
}

func (f *fakeRunner) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.threads)
}

// fakeThreadMem is the conversation memory the alert path touches.
type fakeThreadMem struct {
	mu       sync.Mutex
	history  []wire.Message
	bound    [][2]string
	sent     []string
	channels []string // "thread=channel", in the order noted
}

func (m *fakeThreadMem) Get(context.Context, string) ([]wire.Message, error) { return m.history, nil }
func (m *fakeThreadMem) MarkRcaSent(_ context.Context, t string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, t)
	return nil
}
func (m *fakeThreadMem) SetCluster(_ context.Context, t, c string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bound = append(m.bound, [2]string{t, c})
	return nil
}

func (m *fakeThreadMem) SetChannel(_ context.Context, t, c string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.channels = append(m.channels, t+"="+c)
	return nil
}

// fakeIncidentMem is the incident store's investigation side.
type fakeIncidentMem struct {
	mu       sync.Mutex
	recall   string
	resolved []incidents.RecentResolved
	stored   []incidents.Incident
	storeErr error
	repeats  [][2]int64
	asked    []string                  // the alertname each ResolvedRecently was asked for
	onStore  func(ctx context.Context) // runs first in Store, outside the lock
}

func (m *fakeIncidentMem) Store(ctx context.Context, in incidents.Incident) (int64, error) {
	if m.onStore != nil {
		m.onStore(ctx)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.storeErr != nil {
		return 0, m.storeErr
	}
	m.stored = append(m.stored, in)
	return 42, nil
}

func (m *fakeIncidentMem) RecallIncidents(context.Context, map[string]string, string) (string, error) {
	return m.recall, nil
}

func (m *fakeIncidentMem) ResolvedRecently(_ context.Context, name string, _ int, _ *incidents.Scope) ([]incidents.RecentResolved, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, name)
	return m.resolved, nil
}

func (m *fakeIncidentMem) MarkRepeat(_ context.Context, id, of int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.repeats = append(m.repeats, [2]int64{id, of})
	return nil
}

type gateCall struct {
	Thread, Name, Outcome, Detail string
	Extra                         map[string]any
}

type fakeGates struct {
	mu    sync.Mutex
	calls []gateCall
}

func (g *fakeGates) Gate(_ context.Context, thread, name, outcome, detail string, extra map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, gateCall{thread, name, outcome, detail, extra})
}

type fakeProposer struct {
	mu    sync.Mutex
	calls []Proposal
}

func (p *fakeProposer) Propose(_ context.Context, pr Proposal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, pr)
}

// rig is one replica with its Worker over fakes.
type rig struct {
	w       *world
	r       *Router
	wk      *Worker
	run     *fakeRunner
	mem     *fakeThreadMem
	inc     *fakeIncidentMem
	gates   *fakeGates
	propose *fakeProposer
}

func newRig(w *world, mutate ...func(*WorkerDeps)) *rig {
	g := &rig{w: w, run: &fakeRunner{answer: "ok"}, mem: &fakeThreadMem{}, inc: &fakeIncidentMem{}, gates: &fakeGates{}, propose: &fakeProposer{}}
	d := WorkerDeps{Runner: g.run, Memory: g.mem, Incidents: g.inc, Gates: g.gates, Proposer: g.propose,
		SkillNames: func() []string { return []string{"a-skill"} }, MentionToolRounds: 2}
	d.Repeat.WindowHours, d.Repeat.MaxIterations = 24, 3
	d.Oncall = []string{"U1", "U2"}
	for _, m := range mutate {
		m(&d)
	}
	g.wk = NewWorker(d)
	g.r = w.routerFor(g.wk)
	g.wk.Attach(g.r)
	return g
}

// start registers the job and runs it to the end (what HandleAlert does for a fresh one).
func (g *rig) start(job Job) {
	g.r.Register(ctx, job)
	g.wk.Investigate(context.WithoutCancel(ctx), job)
	g.r.Wait()
}

func at(s string) time.Time { t, _ := time.Parse(time.RFC3339Nano, s); return t }
