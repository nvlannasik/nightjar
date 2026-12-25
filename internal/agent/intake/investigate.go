package intake

import (
	"context"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Runner runs one investigation: *loop.Investigator.
type Runner interface {
	Investigate(ctx context.Context, threadID, userMessage string, o loop.InvestigateOptions) (string, error)
}

// ThreadMemory is the conversation memory the alert path touches: *memory.Conversation.
type ThreadMemory interface {
	Get(ctx context.Context, thread string) ([]wire.Message, error)
	MarkRcaSent(ctx context.Context, thread string) error
	SetCluster(ctx context.Context, thread, cluster string) error
	// SetChannel notes the thread's channel: what a question from the dashboard answers in, from the first run on.
	SetChannel(ctx context.Context, thread, channel string) error
}

// IncidentMemory is the incident store's side of an investigation: *incidents.Store.
type IncidentMemory interface {
	Store(ctx context.Context, in incidents.Incident) (int64, error)
	RecallIncidents(ctx context.Context, labels map[string]string, queryText string) (string, error)
	ResolvedRecently(ctx context.Context, alertname string, hours int, scope *incidents.Scope) ([]incidents.RecentResolved, error)
	MarkRepeat(ctx context.Context, id, of int64) error
}

// GateRecorder is trace.Recorder's Gate: the app layer's gates (the card, the grounding check).
type GateRecorder interface {
	Gate(ctx context.Context, thread, name, outcome, detail string, extra map[string]any)
}

// Proposal is what the remediation proposal step reads once the incident is stored.
type Proposal struct {
	Channel, ThreadTs string
	IncidentID        int64
	Labels            map[string]string
	RCA               string
	Timeline          string // the framed change timeline the model saw
	Memory            string // the recall block the model saw (3e cuts it to 1600 characters)
}

// Proposer is guarded remediation's entry (3e): called after the incident is stored, never for an
// answer that asked the human for input. nil, or until 3e, nothing happens.
type Proposer interface {
	Propose(ctx context.Context, p Proposal)
}

// WorkerDeps is what the alert investigation needs beyond the Router. Runner, Memory and Incidents
// are required; every func may be nil (nothing).
type WorkerDeps struct {
	Runner    Runner
	Memory    ThreadMemory
	Incidents IncidentMemory
	Gates     GateRecorder
	Proposer  Proposer

	// Remediations is recallRemediations: what was done about this alert before ("" = none).
	Remediations func(ctx context.Context, labels map[string]string) string
	// Collect is the change timeline (changes.CollectChanges bound to its deps): it binds the alert's
	// cluster itself, since it runs before the investigation does.
	Collect func(ctx context.Context, labels map[string]string, alertAt time.Time, subjects []string, threadID string) (*changes.ChangeTimeline, error)
	// VMFor is the registered VM an alert's host label names (nil = never a VM incident).
	VMFor func(ctx context.Context, labels map[string]string) *loop.VMTarget
	// ToolNames are the MCP tool names the injection detector knows; SkillNames every registered
	// playbook (a name we ship is never an invention).
	ToolNames  func(ctx context.Context) []string
	SkillNames func() []string
	// Reformat is reformatToConversation, a light-route LLM call (nil = a leaked RCA is kept as is).
	Reformat func(ctx context.Context, text string) (string, error)
	// Summarize writes the incident's headline and cause (summary.Summarizer.Summarize): the last step
	// after the store, best effort, with a limit of its own (nil = none).
	Summarize func(ctx context.Context, incidentID int64) error

	// InvestigationTimeout (INVESTIGATION_TIMEOUT_SECONDS) also bounds the steps after the store (the
	// proposal is an LLM call plus reads); zero is the config default, 300 s.
	InvestigationTimeout time.Duration
	// Cutoff ends when shutdown can wait no longer (its deadline minus a margin): the steps after the
	// store end with it too, through their own ctx rather than a SIGKILL mid-write (nil = never).
	Cutoff context.Context

	Repeat            config.Repeat
	Oncall            []string // SLACK_ONCALL_USERS
	MentionToolRounds int
}

// Worker is the Investigator and Followup the Router calls (Attach it to its Router first): the
// alert investigation that runs in the background after routing, and the posting of its result.
type Worker struct {
	WorkerDeps
	r *Router
}

var (
	_ Investigator = (*Worker)(nil)
	_ Followup     = (*Worker)(nil)
)

// NewWorker returns a Worker; Attach it before the first alert.
func NewWorker(d WorkerDeps) *Worker { return &Worker{WorkerDeps: d} }

// Attach binds the Router the Worker queues, tracks and finishes through; the Router holds the Worker
// as its Investigator, so one of the two is wired after the other.
func (w *Worker) Attach(r *Router) { w.r = r }

// Investigate queues the job on its thread and returns; ctx carries values only. The goroutine runs on
// the drain's cancellation (TurnCtx), and Finish runs on EVERY exit: it closes an incident a resolve
// beat to the store and unregisters the run.
func (w *Worker) Investigate(ctx context.Context, job Job) {
	r := w.r
	turn, stop := r.TurnCtx(ctx)
	r.bg.Add(1)
	// The job rides the meta: a drain that cuts the run keeps it for the next pod (CutNotifier).
	done := r.Track(slack.Accepted{Channel: job.Channel, ThreadTs: job.ThreadTs, Kind: slack.KindAlert, Resume: &job})
	stored := new(bool)
	// Linked into the thread's chain before this returns: jobs for one thread run in the order given.
	res := r.Queue.Go(turn, job.ThreadTs, func(tc context.Context) error { return w.turn(turn, tc, job, stored, done) })
	go func() {
		defer r.bg.Done()
		defer stop()
		defer done()
		defer func() { r.Finish(ctx, job.ThreadTs, job.Labels, *stored) }()
		if err := <-res; err != nil {
			slog.DebugContext(turn, "alert turn ended without an answer", "thread", job.ThreadTs, "err", err)
		}
	}()
}

// turn is one run under the thread's lock and the semaphore. turn is the ctx the drain cancels; tc the
// one the lock hands out. An error ends in the thread unless the drain cut the run: then the restart
// notice or the resume job is the thread's one message, and what the run ended with is not an error.
func (w *Worker) turn(turn, tc context.Context, job Job, stored *bool, posted func()) error {
	release, err := w.r.Acquire(tc)
	if err != nil {
		return err
	}
	defer release()
	// A panic anywhere in the run (prepare, the model, rendering) ends as the error line, never the pod.
	err = slack.Guard(tc, "alert investigation", func() error { return w.alert(tc, job, stored, posted) })
	if err == nil {
		return nil
	}
	slog.ErrorContext(tc, "background investigation failed", "thread", job.ThreadTs, "err", err)
	if slack.TurnCut(turn, err) {
		return err
	}
	if _, perr := w.r.Poster.Post(tc, slackx.Message{Channel: job.Channel, ThreadTS: job.ThreadTs, Text: llm.UserFacingError(err, llm.WorkAlert)}); perr != nil {
		slog.ErrorContext(tc, "failed to post error notice", "thread", job.ThreadTs, "err", perr)
	}
	return nil
}

// alertCluster is the cluster option of the alert's run: nil in single-cluster mode (resolve from the
// thread), else a pointer, to "" when the alert names none the registry knows.
func alertCluster(labels map[string]string, reg cluster.Registry) *string {
	name, applies := cluster.AlertCluster(labels, reg)
	if !applies {
		return nil
	}
	return &name
}
