package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/bench"
	"github.com/nvlannasik/nightjar/internal/agent/api"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/digest"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/mcpsqs"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/agent/overview"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/internal/agent/users"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/db"
	wirellm "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
	"github.com/nvlannasik/nightjar/pkg/telemetry"
	"github.com/nvlannasik/nightjar/prompts"
)

// Build wires the agent in the 3d/3e order: data stores, MCP and LLM, recording and investigation, then
// the remaining components. It connects (Postgres + migrations, Valkey, MCP) and fails with a message
// naming the missing piece, as TS's boot did; where TS ran a fallback instead (no DB_HOST, no Valkey) so
// does Build. A constructor's panic on a missing dependency becomes the error, and whatever was opened
// is closed again. It starts no loop: Run does.
func Build(ctx context.Context, cfg config.Config, ext External) (a *Agent, err error) {
	if ext.HTTP == nil {
		ext.HTTP = http.DefaultClient
	}
	if ext.Getenv == nil {
		ext.Getenv = os.Getenv
	}
	ag := &Agent{cfg: cfg, ext: ext}
	defer func() {
		if p := recover(); p != nil {
			slog.ErrorContext(ctx, "wiring panicked", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			a, err = nil, fmt.Errorf("wiring: %v", p)
		}
		if err != nil {
			ag.closeClients()
		}
	}()
	for _, stage := range []func(context.Context) error{
		ag.checkSlack, ag.buildStores, ag.buildClients, ag.buildInvestigation, ag.buildRemediation, ag.buildSlack,
	} {
		if err = stage(ctx); err != nil {
			return nil, err
		}
	}
	ag.buildLoops()
	return ag, nil
}

// checkSlack: TS's Bolt App refused to start without a bot token. Without SLACK_APP_TOKEN TS fell back
// to HTTP Mode (the Events API on a public URL); the Go agent has Socket Mode only, so it refuses rather
// than start deaf to every mention.
func (a *Agent) checkSlack(context.Context) error {
	switch {
	case a.cfg.Slack.BotToken == "":
		return errors.New("SLACK_BOT_TOKEN is not set")
	case a.cfg.Slack.AppToken == "":
		return errors.New("SLACK_APP_TOKEN is not set: the Go agent runs Slack in Socket Mode only (TS's HTTP Mode is not ported)")
	case a.ext.Slack == nil:
		return errors.New("no Slack client")
	}
	slog.Info("Slack mode: Socket Mode (WebSocket). Alertmanager webhook served on standalone Express.")
	return nil
}

// buildStores is step 1 (TS initialize()): the pool with the migrations run at startup, the cache, and
// every store over them. A nil pool or cache is TS's no-op store, never a typed nil in an interface.
func (a *Agent) buildStores(ctx context.Context) error {
	reg, err := cluster.NewRegistry(a.cfg.MCP)
	if err != nil {
		return err
	}
	a.reg = reg
	if err := a.openPool(ctx); err != nil {
		return err
	}
	if a.cache, err = cache.New(ctx, a.cfg.Cache()); err != nil {
		return err
	}
	if m := a.cfg.Memory; a.cache != nil {
		slog.Info(fmt.Sprintf("Redis connected %s:%d db=%d tls=%t", m.RedisHost, m.RedisPort, m.RedisDB, m.RedisTLS))
	} else {
		slog.Info("Memory backend: in-memory")
	}
	a.mem = memory.New(a.cache)
	a.usage = usage.New(a.pool)
	a.traceStore = trace.NewStore(a.pool)
	a.incidents = incidents.New(a.pool, reg, incidents.WithOnStored(a.usage.LinkToIncident))
	a.remStore = remediation.NewStore(a.pool)
	a.checks = remediation.NewCheckStore(a.pool)
	a.vmStore = vm.NewStore(a.pool)
	a.pmStore = postmortem.NewStore(a.pool)
	a.digests = digest.NewStore(a.pool)
	if a.pool != nil {
		return a.buildAccounts(ctx)
	}
	return nil
}

// apiMaxConns bounds the dashboard API's own pool (R21): internet traffic waits for these, never for a
// connection an investigation or /health needs.
const apiMaxConns = 3

const apiDBTimeout = 5 * time.Second

// buildAccounts runs after the migrations (openPool): the API's own pool (it connects when first used), the first admin from the
// environment, the API, and the housekeeping hooks the poll tick calls. The prunes are the agent's work, so
// they use its pool: a flood that fills the API's cannot stall the tick.
func (a *Agent) buildAccounts(ctx context.Context) (err error) {
	dc := a.dbConfig()
	dc.Max = apiMaxConns
	dc.ConnectTimeout, dc.StatementTimeout = apiDBTimeout, apiDBTimeout // a hung Postgres must not hold requests for minutes
	if a.apiPool, err = db.NewLazyPool(ctx, dc); err != nil {
		return fmt.Errorf("dashboard API pool: %w", err)
	}
	st, ss, th := users.NewStore(a.apiPool), users.NewSessions(a.apiPool), users.NewThrottle(a.apiPool)
	// the agent's own pool, whose limits are the agent's: a slow Postgres must not keep the agent from starting
	if _, err := users.Bootstrap(ctx, users.NewStore(a.pool), a.cfg.Auth.AdminUsername, a.cfg.Auth.AdminPassword); err != nil {
		return fmt.Errorf("first admin: %w", err)
	}
	var names []string
	if a.reg.Strict {
		names = a.reg.Names
	}
	dir := people.New(a.ext.Slack)
	d := api.Deps{Users: st, Sessions: ss, Throttle: th, Now: time.Now,
		Incidents: incidents.New(a.apiPool, a.reg), Clusters: names,
		Remediations: remediation.NewStore(a.apiPool), Usage: usage.New(a.apiPool), Trace: trace.NewStore(a.apiPool),
		Postmortems: postmortem.NewStore(a.apiPool), Overview: overview.New(a.apiPool), Digests: digest.NewStore(a.apiPool), Names: dir,
		Hosts: hostsSource{vm.NewStore(a.apiPool), a}, HostClusters: a.hostClusters(),
		Conversations: convSource{a}, Recall: a.alertRecall(),
		Profiles: dir, Decisions: remediation.NewStore(a.apiPool), Skills: func() *skills.Registry { return a.skills }, BenchHistory: bench.History,
		Prices: llm.BackendPrices(a.ext.Getenv), TracingURL: strings.TrimRight(a.cfg.Dashboard.TracingUIURL, "/")}
	a.topologyDeps(&d)
	srv, err := api.New(d)
	if err != nil {
		return fmt.Errorf("dashboard API: %w", err)
	}
	a.api, a.now = srv, time.Now
	a.pruneThrottle, a.pruneSessions = users.NewThrottle(a.pool).Prune, users.NewSessions(a.pool).Prune
	return nil
}

// alertRecall is the agent's own recall, read on the API's pool: one implementation of "what the model reads".
func (a *Agent) alertRecall() api.RecallReader {
	return remediation.AlertRecall(incidents.New(a.apiPool, a.reg), remediation.NewStore(a.apiPool), a.reg)
}

func (a *Agent) dbConfig() db.Config {
	d := a.cfg.Incidents.DB
	return db.Config{Host: d.Host, Port: d.Port, User: d.User, Password: d.Password, Name: d.Name, SSLMode: d.SSLMode}
}

func (a *Agent) openPool(ctx context.Context) error {
	d := a.cfg.Incidents.DB
	if !a.cfg.Incidents.Enabled {
		slog.Info("Incident memory: disabled (set DB_HOST to enable)")
		return nil
	}
	pool, err := db.NewPool(ctx, a.dbConfig())
	if err != nil {
		return fmt.Errorf("postgres %s:%d/%s: %w", d.Host, d.Port, d.Name, err)
	}
	a.pool = pool
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil { // advisory-locked: safe beside a TS pod
		return fmt.Errorf("migrations: %w", err)
	}
	slog.Info(fmt.Sprintf("Incident memory: Postgres %s:%d/%s sslmode=%s", d.Host, d.Port, d.Name, d.SSLMode))
	return nil
}

// buildClients is step 2: the ONE dispatcher on SQS_RESPONSE_QUEUE_NAME (private-llm and GitOps), the
// MCP chain (central + bridges → cluster router → vm.WithTools outermost) connected, the masked LLM
// client, and the GitOps client on that same dispatcher.
func (a *Agent) buildClients(ctx context.Context) error {
	routes, err := llm.RouterRegistry(a.cfg.LLM.Provider, a.ext.Getenv)
	if err != nil {
		return err
	}
	if llm.UsesWorker(a.cfg, routes) {
		if a.dispatcher, err = a.newDispatcher(ctx, a.cfg.LLM.SQS.ResponseQueue, a.cfg.LLM.SQS.PollWaitSeconds); err != nil {
			return err
		}
	}
	if err := a.connectTools(ctx); err != nil {
		return err
	}
	if a.llm, err = llm.NewClient(a.cfg, llm.BuildDeps{HTTP: a.ext.HTTP, Dispatcher: a.dispatcher, Getenv: a.ext.Getenv}); err != nil {
		return err
	}
	if a.gitops, err = gitops.New(a.cfg.Gitops, a.dispatcher, a.ext.Getenv, a.ext.HTTP); err != nil {
		return err
	}
	a.loopDeps.Budget = budget.ResolveBudget(routes, a.cfg.LLM.Provider, a.cfg.LLM.MaxTokens)
	return nil
}

// newDispatcher is a dispatcher over the process's one SQS client, nil without one: whatever needs it
// then refuses with its own message (llm.NewClient, gitops.New, the bridge check).
func (a *Agent) newDispatcher(ctx context.Context, queue string, pollWait int) (*sqsrpc.Dispatcher, error) {
	if a.ext.SQS == nil {
		return nil, nil
	}
	if a.sqs == nil {
		c, err := a.ext.SQS(ctx)
		if err != nil {
			return nil, err
		}
		a.sqs = c
	}
	return sqsrpc.NewDispatcher(a.sqs, queue, sqsrpc.Options{PollWaitSeconds: int32(pollWait)}), nil
}

// connectTools builds the MCP chain and connects it (TS: mcp.connect() first in initialize()).
func (a *Agent) connectTools(ctx context.Context) error {
	m := a.cfg.MCP
	o := mcpclient.HTTPOptions{ToolTimeout: m.ToolTimeout}
	var central mcpclient.Tools
	if m.Transport == "http" {
		central = mcpclient.NewHTTP(m.HTTPURL, m.AuthToken, o)
	} else {
		central = mcpclient.NewStdio(m.StdioCommand, m.StdioArgs, o)
	}
	for _, b := range a.reg.Bridges {
		if b.URL != "" || a.mcpDispatcher != nil {
			continue
		}
		d, err := a.newDispatcher(ctx, m.SQSResponseQueue, 0) // devops-mcp-response.fifo: never the LLM queue
		if err != nil {
			return err
		}
		if d == nil {
			return fmt.Errorf(`MCP_SQS_CLUSTERS: cluster "%s" needs the SQS dispatcher (MCP_SQS_RESPONSE_QUEUE)`, b.Name)
		}
		a.mcpDispatcher = d
	}
	tools := cluster.NewMCP(a.reg, central, func(b cluster.Bridge) mcpclient.Tools {
		if b.URL != "" {
			return mcpclient.NewHTTP(b.URL, m.AuthToken, mcpclient.HTTPOptions{ToolTimeout: m.ToolTimeout, Remote: b.Name})
		}
		return mcpsqs.NewClient(a.mcpDispatcher, b.Name, b.RequestQueue, mcpsqs.Options{CallTimeout: m.ToolTimeout})
	})
	if len(a.cfg.VM.Tokens) > 0 {
		tools = vm.WithTools(tools, a.vmStore, vm.ToolOptions{Scope: vm.ScopeFrom(a.reg.Local)})
	}
	a.tools = tools
	if err := tools.Connect(ctx); err != nil {
		return fmt.Errorf("MCP: %w", err)
	}
	return nil
}

// buildInvestigation is step 3: the embedded skills (TS logs each at boot), the recorder (a sink only
// with Postgres and TRACE_ENABLED) wrapped around the tool chain, the investigator and its second budget
// check once MCP is connected.
func (a *Agent) buildInvestigation(ctx context.Context) error {
	sk, err := skills.Load(prompts.Skills())
	if err != nil {
		return err
	}
	a.skills = sk
	for _, s := range sk.All() {
		slog.Info(fmt.Sprintf("[skills] %s (%d chars, when=%s) — %s", s.Name, s.Chars, s.WhenSource, s.Description))
	}
	var sink trace.Sink // a nil interface: a typed nil would read as "enabled"
	if a.pool != nil && a.cfg.Trace.Enabled {
		sink = a.traceStore
	}
	a.recorder = trace.New(sink, "prod", a.cfg.Trace.SHA)
	// TS instrumentMCP(withVm(createMcp)): ONE recorded chain, before any consumer takes it, so the
	// remediator's reads, dry-runs and writes, the change timeline, correlation, onboarding and the vm
	// tools are recorded inside an open run. loop.New's own wrap is then a no-op (no double events).
	a.tools = trace.InstrumentMCP(a.tools, a.recorder)
	d := &a.loopDeps
	d.LLM, d.MCP, d.Memory, d.Skills, d.Recorder, d.Usage = a.llm, a.tools, a.mem, sk, a.recorder, a.usage
	d.Clusters, d.Config = a.reg, a.cfg
	d.ThreadClusterFallback = intake.ThreadClusterFallback(a.incidents)
	if a.inv, err = loop.New(*d); err != nil {
		return err
	}
	return a.inv.Init(ctx)
}

// threadCluster is the remediator's ThreadCluster: the investigator's binding, ok=false for none.
func (a *Agent) threadCluster(ctx context.Context, thread string) (string, bool) {
	name := a.inv.ThreadCluster(ctx, thread)
	return name, name != ""
}

func port(cfg config.Config) string { return ":" + strconv.Itoa(cfg.Port) }

// topologyDeps sets what the Topology and Clusters pages read: the configuration, the router registry (and
// why it could not be read), and the tools and the model cache, which exist only after the API does and are
// looked up when asked.
func (a *Agent) topologyDeps(d *api.Deps) {
	d.Config = a.cfg
	d.Routes, d.RoutesErr = llm.RouterRegistry(a.cfg.LLM.Provider, a.ext.Getenv)
	d.LocalTools, d.Model = a.listLocalTools, a.peekModel
	d.Decider = a.decider // the approval flow, built after the API
	d.Asker = a.asker     // the Slack app, built after the API
}

// listLocalTools is the local cluster's tool list, looked up when asked: the API is built before the MCP client.
func (a *Agent) listLocalTools(ctx context.Context) ([]wirellm.ToolDefinition, error) {
	if a.tools == nil {
		return nil, errors.New("MCP is not connected")
	}
	return cluster.LocalTools(telemetry.Unsampled(ctx), a.reg, a.tools)
}

// peekModel is the shared model cache's Peek (never waits); none before it is built.
func (a *Agent) peekModel(ctx context.Context, cl, ns string) *onboarding.ClusterModel {
	if a.models == nil {
		return nil
	}
	return a.models.Peek(telemetry.Unsampled(ctx), cl, ns) // the page's read, not an investigation: no trace
}
