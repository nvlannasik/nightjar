// Package app is the agent's composition root (TS index.ts, src/app/index.ts and DevOpsAgent's
// constructor + initialize()): Build wires the 3a–3e packages in their binding order, Handler serves
// /alert, /health and /vm/*, and Run starts the loops TS started. Shutdown stops it in the 3e order.
package app

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/api"
	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/digest"
	"github.com/nvlannasik/nightjar/internal/agent/feedback"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/subagent"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/approval"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/internal/agent/slackapp"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/internal/agent/vm/watch"
	napi "github.com/nvlannasik/nightjar/pkg/aws"
	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"github.com/nvlannasik/nightjar/pkg/slackx"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

// SlackClient is the Slack side the binary injects: *slackx.Client (Web API + the socket-mode loop).
type SlackClient interface {
	slackx.Poster
	slackx.Reader
	Run(ctx context.Context, h slackx.Handler) error
	Ready() <-chan struct{} // closed at the first socket connection
}

// External is what the binary injects: the clients that reach outside the process and that Build does
// not make from config itself. Tests pass fakes.
type External struct {
	// SQS builds the one SQS client every dispatcher shares (pkg/aws.NewSQSClient with the AWS_* auth).
	// It is called once, only when something needs SQS; nil = none, and whatever needs one refuses.
	SQS func(ctx context.Context) (napi.SQSAPI, error)
	// HTTP is the LLM backends' client and the in-process GitOps mode's GitHub client; nil = http.DefaultClient.
	HTTP   *http.Client
	Slack  SlackClient
	Getenv func(string) string // the router's LLM_BACKEND_* registry and GITOPS_MODE=in-process; nil = os.Getenv
}

// Agent is the wired agent. Its fields are what Shutdown runs the 3e SIGTERM order over.
type Agent struct {
	cfg config.Config
	ext External
	reg cluster.Registry

	// data stores (3d/3e step 1); pool nil without DB_HOST, cache nil unless MEMORY_BACKEND=redis
	pool       *pgxpool.Pool
	apiPool    *pgxpool.Pool // the dashboard API's own, so a read never takes one of pool's connections (a decision's write runs on pool)
	cache      cache.Client
	mem        *memory.Conversation
	usage      *usage.Store
	traceStore *trace.Store
	incidents  *incidents.Store
	remStore   *remediation.Store
	checks     *remediation.CheckStore
	vmStore    *vm.Store
	pmStore    *postmortem.Store
	digests    *digest.Store
	api        *api.Server // nil without Postgres
	// models is the cluster model cache the Slack tour and the dashboard share; nil until buildSlack, which is
	// after the API is built, so the API looks it up when asked.
	models *onboarding.ClusterModelCache

	// sign-in housekeeping, set only with Postgres; now is the clock (time.Now unless a test sets it).
	now           func() time.Time
	pruneThrottle func(context.Context, time.Time) (int64, error)
	pruneSessions func(context.Context, time.Time) (int64, error)

	// clients (step 2): dispatcher serves the private-llm backends and the GitOps client, mcpDispatcher
	// the SQS bridges; each nil when nothing needs it. tools is the one chain the loop, the remediator and
	// intake share (vm.WithTools outermost); llm is masked and NOT instrumented (each consumer wraps it).
	sqs           napi.SQSAPI
	dispatcher    *sqsrpc.Dispatcher
	mcpDispatcher *sqsrpc.Dispatcher
	tools         mcpclient.Tools
	llm           llm.Client
	gitops        gitops.Client
	skills        *skills.Registry
	timelines     *changes.TimelineCache // the rollback gate's per-thread copy, filled by the change timeline

	// recording and investigation (step 3)
	recorder *trace.Recorder
	loopDeps loop.Deps
	inv      *loop.Investigator

	// components (step 4)
	remediator *remediation.Remediator
	flow       *approval.Flow
	lifecycle  *incidents.IncidentLifecycle
	shared     slack.Shared
	router     *intake.Router
	app        *slackapp.App
	notifier   *slack.CutNotifier
	resumer    *intake.Resumer
	digest     *digest.Scheduler
	hostWatch  *watch.Watch

	// loops: one cancel per shutdown step, one wait group for them all
	server                              *http.Server
	runCtx, resumeCtx, pollCtx          context.Context
	cancelRun, cancelResume, cancelPoll context.CancelFunc
	loops                               sync.WaitGroup
	cancelCutoff                        context.CancelFunc // ends intake's steps after the store (Shutdown, I2)
	stopping                            atomic.Bool
	fatalMu                             sync.Mutex
	fatal                               error
}

// buildRemediation is the 3e half of step 4: the remediator over the SAME tools as the loop (an approved
// VM restart runs through the virtual tool), the approval flow (Proposer + OnAction), the lifecycle.
func (a *Agent) buildRemediation(context.Context) error {
	cfg := a.cfg
	tl := changes.NewTimelineCache()
	a.timelines = tl
	a.remediator = remediation.New(remediation.Deps{
		Tools: a.tools, LLM: a.llm, Store: a.remStore, Checks: a.checks, GitOps: a.gitops, Memory: a.mem,
		Trace: a.recorder, Usage: a.usage, Clusters: &a.reg, ThreadCluster: a.threadCluster,
		Timeline: func(ctx context.Context, thread string) *changes.ChangeTimeline {
			return changes.TimelineFor(ctx, tl, a.incidents, thread)
		},
		VerifyDelay: cfg.Remediation.VerifyDelay, ToolTimeout: cfg.MCP.ToolTimeout,
	})
	a.flow = &approval.Flow{
		Remediation: a.remediator, Poster: a.ext.Slack, Cards: a.remStore, Gates: a.recorder,
		Note: approval.NoteIn(a.mem), Approvers: approval.ApproversOf(cfg.Slack.ApproverUsers, cfg.Slack.OncallUsers),
		PollEvery: cfg.Remediation.VerifyPoll, AfterTick: a.reconcileAndPrune, Begin: a.beginDecision,
	}
	if a.reg.Strict { // left nil in single-cluster mode: the card is unchanged
		a.flow.ThreadCluster = a.inv.ThreadCluster
	}
	a.lifecycle = &incidents.IncidentLifecycle{Mem: a.incidents, MCP: a.tools, Reg: a.reg,
		Cfg: cfg.Incidents.Reconcile, LearnReaction: cfg.Slack.LearnReaction}
	return nil
}

// sources are the GitOps-backed readers, each a nil interface without a client (never a typed nil).
func (a *Agent) sources() (changes.GitHistory, onboarding.Locator) {
	if a.gitops == nil {
		return nil, nil
	}
	return gitops.HistorySource{C: a.gitops}, gitops.LocateSource{C: a.gitops}
}

// buildSlack is the 3d half of step 4, in its order: Shared, Worker, Router (Attach), App, the
// postmortem hook, the cut notifier (Forget = r.Forget), the resumer; then the digest and host-watch.
func (a *Agent) buildSlack(context.Context) error {
	cfg := a.cfg
	history, locator := a.sources()
	overlay := gitops.OverlayResolverFor(a.tools)
	graphs := correlation.NewGraphs(a.tools, a.reg)
	dedup, inflight, resume := alerts.NewDedup(a.cache), alerts.NewInFlight(a.cache), alerts.NewResumeQueue(a.cache)
	a.shared = slack.Shared{Queue: slack.NewThreadQueue(slack.NewLock(a.cache, slack.Options{})),
		Sem: slack.NewSemaphore(cfg.MaxConcurrentInvestigations), Work: slack.NewInFlightWork[slack.Accepted]()}
	cutoff, cancelCutoff := context.WithCancel(context.Background())
	a.cancelCutoff = cancelCutoff
	cd := changes.Deps{Tools: a.tools, History: history, Overlay: overlay, Reg: a.reg, Cache: a.timelines}
	w := intake.NewWorker(intake.WorkerDeps{
		Runner: a.inv, Memory: a.mem, Incidents: a.incidents, Gates: a.recorder, Proposer: a.flow,
		Remediations: approval.Recaller(a.remStore, a.reg),
		Collect: func(ctx context.Context, labels map[string]string, at time.Time, subjects []string, thread string) (*changes.ChangeTimeline, error) {
			return changes.CollectChanges(ctx, cd, labels, at, subjects, thread)
		},
		VMFor: a.vmFor(), ToolNames: a.toolNames, SkillNames: a.skillNames,
		Reformat: intake.NewReformatter(a.llm, a.recorder, a.usage).Reformat, Summarize: a.summarizer(),
		InvestigationTimeout: cfg.InvestigationTimeout, Cutoff: cutoff, Repeat: cfg.Repeat, Oncall: cfg.Slack.OncallUsers,
		MentionToolRounds: cfg.MentionToolRounds,
	})
	a.router = intake.New(intake.Deps{Shared: a.shared, Channel: cfg.Slack.AlertChannel, Token: cfg.AlertWebhookToken,
		Reg: a.reg, Poster: a.ext.Slack, Dedup: dedup, InFlight: inflight, Store: a.incidents, Tools: a.tools,
		Graphs: graphs, Investigator: w, Followup: w, DelegationHint: a.delegationHint,
		AutoSeverities: cfg.Postmortem.AutoSeverities, LearnReaction: cfg.Slack.LearnReaction})
	w.Attach(a.router)
	a.models = onboarding.NewClusterModelCache(func(ctx context.Context, cl, ns string) *onboarding.ClusterModel {
		return onboarding.BuildClusterModel(ctx, onboarding.Sources{Tools: a.tools, Graphs: graphs, Locator: locator, Overlay: overlay, Reg: a.reg}, cl, ns)
	}, 0, nil)
	a.app = slackapp.New(a.appDeps(w, dedup, a.models))
	a.router.Postmortem = a.app.AutoPostmortem
	a.notifier = &slack.CutNotifier{Poster: a.ext.Slack, Resume: resume, InFlight: inflight, Forget: a.router.Forget}
	a.resumer = &intake.Resumer{R: a.router, Queue: resume, Stopping: a.stopping.Load}
	a.digest = &digest.Scheduler{Cfg: cfg.Digest, Claims: a.digests, Build: a.healthDigest, Poster: a.ext.Slack}
	a.hostWatch = watch.New(a.vmStore, a.ext.Slack, watch.Config{Enabled: cfg.HostWatch.Enabled, SilentMinutes: cfg.HostWatch.SilentMinutes,
		AlertChannel: cfg.Slack.AlertChannel, HasDB: cfg.Incidents.Enabled, Tokens: len(cfg.VM.Tokens)})
	return nil
}

func (a *Agent) appDeps(w *intake.Worker, dedup *alerts.Dedup, models *onboarding.ClusterModelCache) slackapp.Deps {
	cfg := a.cfg
	d := slackapp.Deps{Shared: a.shared, Poster: a.ext.Slack, Reader: a.ext.Slack, Reg: a.reg,
		Allowed: cfg.Slack.AllowedUsers, Oncall: cfg.Slack.OncallUsers, Approvers: cfg.Slack.ApproverUsers,
		LearnReaction: cfg.Slack.LearnReaction, DashboardURL: cfg.Dashboard.PublicURL,
		MentionToolRounds: cfg.MentionToolRounds, TourToolRounds: cfg.TourToolRounds,
		Inv: a.inv, Replies: w, Mem: a.mem, Incidents: a.incidents, Statuses: a.lifecycle, Dedup: dedup,
		Learner:     feedback.NewLearner(a.incidents, a.llm, a.recorder, a.usage),
		Postmortems: a.pmStore, Drafter: postmortem.NewDrafter(a.llm, a.recorder, a.skills, a.usage),
		Tours: &slackapp.Tours{
			Namespace: func(ctx context.Context, text string) string { return onboarding.TourNamespace(ctx, a.tools, text) },
			Model:     models.Get, LastInventory: a.lastInventory,
		},
		Proposer: a.flow, Digest: a.healthDigest, OnAction: a.flow.OnAction, Stopping: a.stopping.Load,
	}
	if len(cfg.VM.Tokens) > 0 { // TS applyMentionVm: no tokens, no VM binding
		d.VMs = vmTargets{a.vmStore}
	}
	return d
}

// vmFor is TS vmFor: the registered VM an alert's VM_HOST_LABEL names; nil without tokens (never one).
func (a *Agent) vmFor() func(ctx context.Context, labels map[string]string) *loop.VMTarget {
	if len(a.cfg.VM.Tokens) == 0 {
		return nil
	}
	return func(ctx context.Context, labels map[string]string) *loop.VMTarget {
		host := labels[a.cfg.VM.HostLabel]
		if host == "" {
			return nil
		}
		t, _ := vmTargets{a.vmStore}.Registered(ctx, host) // an unreadable store is "not a VM incident"
		return t
	}
}

// vmTargets is the registered VMs as the mention path reads them (TS registered/registeredHosts).
type vmTargets struct{ s *vm.Store }

func (v vmTargets) Hosts(ctx context.Context) ([]loop.VMTarget, error) {
	hs, err := v.s.RegisteredHosts(ctx)
	out := make([]loop.VMTarget, len(hs))
	for i, h := range hs {
		out[i] = loop.VMTarget{Host: h.Host, Units: h.Units}
	}
	return out, err
}

func (v vmTargets) Registered(ctx context.Context, host string) (*loop.VMTarget, error) {
	units, ok, err := v.s.Registered(ctx, host)
	if err != nil || !ok {
		return nil, err
	}
	return &loop.VMTarget{Host: host, Units: units}, nil
}

func (a *Agent) toolNames(ctx context.Context) []string {
	defs, _ := a.tools.ListTools(ctx)
	names := make([]string, len(defs))
	for i, d := range defs {
		names[i] = d.Name
	}
	return names
}

func (a *Agent) skillNames() []string {
	var names []string
	for _, s := range a.skills.All() {
		names = append(names, s.Name)
	}
	return names
}

// delegationHint is subagent.DelegationHint with SUBAGENT_* bound (the two Subjects are one shape).
func (a *Agent) delegationHint(s *correlation.Subjects) string {
	return subagent.DelegationHint((*subagent.Subjects)(s), a.cfg.Subagents)
}

// lastInventory is TS lastToolResult(thread, "k8s_cluster_inventory"); an unreadable thread is none.
func (a *Agent) lastInventory(ctx context.Context, thread string) string {
	h, err := a.mem.Get(ctx, thread)
	if err != nil {
		return ""
	}
	return gates.LastToolResult(h, "k8s_cluster_inventory")
}
