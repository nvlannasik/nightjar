package remediation

import (
	"context"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

// RemediationStore is the remediations table as the Remediator uses it: the duplicate-card lookup and
// the proposal insert (Task 12), the approval claim, the reject (Decline), the finish, the orphan-delete backup and
// the stale-card sweep (Task 14). *Store is it.
// Small on purpose: replay's accept-all store and unit fakes plug in without Postgres.
type RemediationStore interface {
	Propose(ctx context.Context, incidentID *int64, action string, params map[string]any, cluster string) (int64, ProposeResult)
	PendingFor(ctx context.Context, target string) (int64, bool, error)
	ClaimForExecution(ctx context.Context, id int64, approvedBy string) (ClaimResult, error)
	Decline(ctx context.Context, id int64, by string) (ClaimKind, error)
	Lapsed(ctx context.Context, id int64) (bool, error)
	Finish(ctx context.Context, id int64, ok bool, result string)
	SaveBackup(ctx context.Context, id int64, manifest any)
	ExpireStale(ctx context.Context) []ExpiredCard
	SweepExecuting(ctx context.Context, olderThan time.Duration) ([]Swept, error)
}

// CheckScheduler is the verification checks as the Remediator uses them (Task 14): schedule one when a
// card is applied, claim the due ones and settle each. *CheckStore is it.
type CheckScheduler interface {
	Enabled() bool
	Schedule(ctx context.Context, remediationID int64, channel, threadTS string, target Target, before *gitops.PodHealth, delay time.Duration) bool
	ScheduleAwaiting(ctx context.Context, remediationID int64, channel, threadTS string, target Target, expect ApplyExpectation, poll, wait time.Duration) bool
	ClaimDue(ctx context.Context, limit int) []Check
	MarkApplied(ctx context.Context, id int64, before *gitops.PodHealth, delay time.Duration)
	WaitMore(ctx context.Context, id int64, d time.Duration)
	Expire(ctx context.Context, id int64, detail string)
	Complete(ctx context.Context, id int64, v Verdict, detail string)
	Abandon(ctx context.Context, id int64, detail string)
}

// History is the thread's conversation: *memory.Conversation.
type History interface {
	Get(ctx context.Context, thread string) ([]wire.Message, error)
}

// UsageRecorder is *usage.Store; nil leaves token accounting off.
type UsageRecorder interface {
	Record(ctx context.Context, r usage.Row)
}

var (
	_ RemediationStore = (*Store)(nil)
	_ CheckScheduler   = (*CheckStore)(nil)
	_ UsageRecorder    = (*usage.Store)(nil)
)

// Deps is everything the Remediator reads. Tools, LLM, Store, Checks, Memory and Timeline are required
// (New panics without one); GitOps, Trace, Usage, Clusters, ThreadCluster and ImageExists may be nil.
type Deps struct {
	// Tools is the cluster-routed client: a tool call runs on the ctx's cluster.
	Tools mcpclient.Tools
	// LLM is the raw client; New replaces it with the trace.InstrumentLLM wrapper, so Remediator.LLM is
	// always the recorded one.
	LLM    llm.Client
	Store  RemediationStore
	Checks CheckScheduler
	// GitOps nil = the PR flow is off.
	GitOps gitops.Client
	Memory History
	Trace  *trace.Recorder
	// Timeline is the thread's change timeline (changes.TimelineFor), nil when there is none.
	Timeline func(ctx context.Context, thread string) *changes.ChangeTimeline
	Usage    UsageRecorder
	Clusters *cluster.Registry
	// ThreadCluster is the cluster a thread is bound to; ok=false when it has none.
	ThreadCluster func(ctx context.Context, thread string) (string, bool)
	// VerifyDelay is REMEDIATION_VERIFY_DELAY_SECONDS; 0 = 300 s.
	VerifyDelay time.Duration
	// ToolTimeout bounds an approved write: MCP_TOOL_TIMEOUT_SECONDS (3f feeds cfg.MCP.ToolTimeout); 0 = 45 s.
	ToolTimeout time.Duration
	// Now is the clock (the apply-watch deadline, verdict wording); nil = time.Now.
	Now func() time.Time
	// ImageExists answers the preflight's registry lookup; nil = the real one.
	ImageExists func(ctx context.Context, image string) gitops.ImageAnswer
}

// Remediator is the guarded-remediation half of the agent (TS agent/remediation/remediator.ts).
type Remediator struct {
	Deps
}

// New builds a Remediator. It panics without a required dependency: a wiring fault fails the start,
// never the first proposal.
func New(d Deps) *Remediator {
	for name, missing := range map[string]bool{
		"Tools": d.Tools == nil, "LLM": d.LLM == nil, "Store": d.Store == nil, "Checks": d.Checks == nil,
		"Memory": d.Memory == nil, "Timeline": d.Timeline == nil,
	} {
		if missing {
			panic("remediation: Deps." + name + " is required")
		}
	}
	d.LLM = trace.InstrumentLLM(d.LLM, d.Trace)
	return &Remediator{Deps: d}
}

// KeyCluster is the cluster targetKey locks on: the thread's bound cluster in multi-cluster mode (a
// proposal runs inside the thread's WithCluster), "" otherwise so single-cluster keys stay unchanged.
func (r *Remediator) KeyCluster(ctx context.Context) string {
	if r.Clusters == nil || !r.Clusters.Strict {
		return ""
	}
	name, _, _ := cluster.Current(ctx)
	return name
}
