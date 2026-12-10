package loop

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Investigate runs one investigation of a thread and returns the answer — never an apology while any
// tool round ran. A run that errors is still written to the trace. It wraps the run in the thread's
// correlation id (the Slack thread id: what joins the agent log, the worker log and the thread), the
// LLM route, the cluster binding and its note, and the run's `investigate` span.
func (i *Investigator) Investigate(ctx context.Context, threadID, userMessage string, o InvestigateOptions) (answer string, err error) {
	ctx = logger.WithCorrelationID(ctx, threadID)
	ctx = routed(ctx, o)
	defer func() { i.d.Recorder.Finish(ctx, threadID) }() // a run that throws is exactly the run someone will want to look at
	defer i.recoverRun(ctx, threadID, &err)

	ctx, message, err := i.bind(ctx, threadID, userMessage, o)
	if err != nil {
		return "", err
	}
	ctx, end := trace.InvestigateSpan(ctx, threadID, trace.SpanOpts{Mode: string(o.EffectiveMode()), Namespace: o.Namespace,
		Source: i.d.Recorder.Source(), Depth: o.Depth})
	defer func() { end(err) }()
	defer i.recoverRun(ctx, threadID, &err) // before end: the span records the failure
	return i.run(ctx, threadID, message, o)
}

// recoverRun is the panic contract of the Investigate seam: a panic anywhere in a run is logged with its
// stack, the thread's memory is left without an unanswered tool_use (the next turn would 400 on it),
// and the caller gets an error — never a crash. Deferred; the recorder's Finish still runs after it.
func (i *Investigator) recoverRun(ctx context.Context, threadID string, err *error) {
	r := recover()
	if r == nil {
		return
	}
	logger.FromContext(ctx).Error(fmt.Sprintf("investigation panicked: %v\n%s", r, debug.Stack()))
	i.closeOpenToolUse(ctx, threadID)
	*err = fmt.Errorf("investigation panicked: %v", r)
}

// closeOpenToolUse answers the tool_use blocks the thread ends on, if any, with error results. The read
// and the write are bounded and detached from a cancelled run.
func (i *Investigator) closeOpenToolUse(ctx context.Context, threadID string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	hist, err := i.d.Memory.Get(rctx, threadID)
	if err != nil || len(hist) == 0 || hist[len(hist)-1].Role != "assistant" {
		return
	}
	var synth []wire.ContentBlock
	for _, t := range toolUses(hist[len(hist)-1].Content.Blocks) {
		synth = append(synth, toolResult(t.ID, "Error: the investigation failed unexpectedly before this call was answered."))
	}
	if len(synth) == 0 {
		return
	}
	if err := i.appendClosing(ctx, threadID, synth); err != nil {
		logger.FromContext(ctx).Warn("could not close open tool_use after a panic: " + err.Error())
	}
}

// routed puts the run on its LLM route. A delegate inherits its lead's (the escalation flag is shared:
// once a call fell up into the heavy tier the rest of the investigation skips the light one); a top
// level run with none given is heavy, which is also what the router reads from no route.
func routed(ctx context.Context, o InvestigateOptions) context.Context {
	switch {
	case o.Route != "":
		return llm.WithRoute(ctx, o.Route)
	case llm.RouteOf(ctx) == nil:
		return llm.WithRoute(ctx, llm.RouteHeavy)
	}
	return ctx
}

// bind is TS `investigate()`: the run is about exactly one cluster or none, never a guess. It returns
// the context carrying that binding and the message with its note.
func (i *Investigator) bind(ctx context.Context, threadID, msg string, o InvestigateOptions) (context.Context, string, error) {
	if o.VM != nil {
		// A VM incident: no cluster at all (no Kubernetes, no matcher injection), and its own note.
		return cluster.WithCluster(ctx, nil), cluster.VMNote(o.VM.Host, o.VM.Units, i.d.Config.VM.HostLabel) + "\n\n" + msg, nil
	}
	if !i.d.Clusters.Strict {
		return ctx, msg, nil
	}
	var name string
	switch inherited, bound, set := cluster.Current(ctx); {
	case o.Cluster != nil:
		name = *o.Cluster
	case set:
		// A delegate (<thread>/sub-N) has no binding of its own: it runs inside its lead's.
		if bound {
			name = inherited
		}
	default:
		name = i.ThreadCluster(ctx, threadID)
	}
	reason := "unbound"
	if name == "" && o.EffectiveMode() == ModeAlert {
		reason = "unlabelled"
	}
	note := cluster.Note(cluster.NoteState{Cluster: name, Reason: reason}, i.d.Clusters)
	var bind *string
	if name != "" {
		bind = &name
	}
	return cluster.WithCluster(ctx, bind), note + "\n\n" + msg, nil
}

// ThreadCluster is the cluster a thread is bound to, "" for none (exported: 3d's mention handling and
// askForCluster read the same lookup). A memory error reads as none; past the
// conversation's TTL Deps.ThreadClusterFallback (the incident row, 3d's) is asked.
func (i *Investigator) ThreadCluster(ctx context.Context, threadID string) string {
	if name, _ := i.d.Memory.GetCluster(ctx, threadID); name != "" {
		return name
	}
	if f := i.d.ThreadClusterFallback; f != nil {
		if name, ok := f(ctx, threadID); ok {
			return name
		}
	}
	return ""
}

// startPayload is the run's start event beyond run/source/sha, which the recorder adds.
func startPayload(ctx context.Context, msg string, o InvestigateOptions, tools []wire.ToolDefinition) map[string]any {
	opts := map[string]any{
		"mode": string(o.EffectiveMode()), "trigger": orNil(o.Trigger), "namespace": orNil(o.Namespace),
		"maxToolRounds": nil, "maxIterations": nil, "depth": o.Depth,
	}
	if o.MaxToolRounds != nil {
		opts["maxToolRounds"] = *o.MaxToolRounds
	}
	if o.MaxIterations != nil {
		opts["maxIterations"] = *o.MaxIterations
	}
	p := map[string]any{"phase": "investigate", "otelTraceId": orNil(trace.OtelTraceID(ctx)), "issue": msg, "opts": opts, "tools": tools}
	// Multi-cluster only; absent in single-cluster mode so recorded runs are unchanged.
	if name, bound, set := cluster.Current(ctx); set {
		if bound {
			p["cluster"] = name
		} else {
			p["cluster"] = nil
		}
	}
	return p
}

func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// run is `InvestigationRunner.runInSpan` up to its loop: the user turn, the playbooks, the tools.
func (i *Investigator) run(ctx context.Context, threadID, msg string, o InvestigateOptions) (string, error) {
	log := logger.FromContext(ctx)
	startedAt := i.d.Now()
	all, err := i.d.MCP.ListTools(ctx)
	if err != nil {
		return "", fmt.Errorf("list tools: %w", err)
	}
	log.Info("Investigation started")
	i.d.Recorder.Start(threadID, startPayload(ctx, msg, o, all))
	log.Debug("Issue: " + jsstr.Truncate(msg, 120))

	// A fresh memo per investigation: a follow-up an hour later must be allowed to re-query.
	i.memos.reset(threadID)

	mode := o.EffectiveMode()
	if err := i.openTurn(ctx, threadID, msg); err != nil {
		return "", err
	}
	// Matched on the alert text alone, not on the message the app prepends recalled incidents to: a
	// previous incident's RCA must not select this one's playbook. The mode tag rides the trigger so a
	// skill can declare its own mode condition in frontmatter.
	trigger := o.Trigger
	if trigger == "" {
		trigger = msg
	}
	s := NewRunState(i.threads.SelectForThread(i.d.Skills, threadID, ModeTag(mode)+"\n"+trigger))
	i.persistSkills(ctx, threadID, s.Skills)

	// SECURITY: [WRITE] tools never enter the agentic loop. They are reachable only via the proposal
	// dry-run and the human-approved execution path.
	visible := slices.DeleteFunc(slices.Clone(all), func(t wire.ToolDefinition) bool { return strings.HasPrefix(t.Description, "[WRITE]") })
	maxRounds := o.EffectiveMaxToolRounds()
	if i.delegates != nil {
		visible = i.delegates.Offer(visible, o.Depth, maxRounds)
	}
	// A delegate inherits a deadline instead of taking a fresh one: its whole point is to finish inside
	// the parent's budget.
	deadline := o.Deadline
	if deadline.IsZero() {
		deadline = startedAt.Add(i.d.Config.InvestigationTimeout)
	}
	names := make([]string, len(all))
	for n, t := range all {
		names[n] = t.Name
	}
	rc := &RunCtx{ThreadID: threadID, Mode: mode, Depth: o.Depth, MaxToolRounds: maxRounds, MaxIterations: o.EffectiveMaxIterations(),
		Deadline: deadline, StartedAt: startedAt, Now: i.d.Now, Tools: visible, SystemPrompt: i.system, Opts: o}
	return i.loop(ctx, &runEnv{rc: rc, s: s, all: all, toolNames: names})
}

// openTurn appends this turn's user message: the time context EVERY turn (it used to ride the opening
// message alone, and by turn eleven the newest statement of "now" was 50 minutes old), the staleness
// line for evidence read in an earlier turn, and the follow-up mode instruction. It then restores and
// ages the thread's playbooks.
func (i *Investigator) openTurn(ctx context.Context, threadID, msg string) error {
	log := logger.FromContext(ctx)
	followUp, err := i.d.Memory.HasRca(ctx, threadID)
	if err != nil {
		return err
	}
	hist, err := i.d.Memory.Get(ctx, threadID)
	if err != nil {
		return err
	}
	staleness := StaleEvidenceNotice(hist, i.d.Now())
	body := msg
	if followUp {
		// Explicit mode instruction so the model does not default to the RCA format.
		body = "[FOLLOW-UP — conversation mode, do NOT use RCA format. Out-of-scope requests (code, general questions) are still declined in one line per Scope of Work, even mid-thread.]\n" + msg
	}
	var parts []string
	for _, p := range []string{prompts.TimeContext(i.d.Now()), staleness, body} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if err := i.d.Memory.Append(ctx, threadID, wire.Message{Role: "user", Content: wire.Content{Text: strings.Join(parts, "\n\n")}}); err != nil {
		return err
	}
	if staleness != "" {
		log.Debug("prior evidence is stale — warned the model to re-read")
	}
	i.rehydrateSkills(ctx, threadID)
	if dropped := i.threads.DecayThreadSkills(threadID, skills.CarriedSkills); len(dropped) > 0 {
		log.Info(fmt.Sprintf("playbooks aged out before this turn: %s (re-selected if they still match)", strings.Join(dropped, ", ")))
	}
	return nil
}

// rehydrateSkills rebuilds this thread's playbooks from durable memory when this process has never seen
// the thread (a restart, a rollout, another replica). Names resolve against the LIVE registry: a skill
// deleted since does not come back as a dangling name.
func (i *Investigator) rehydrateSkills(ctx context.Context, threadID string) {
	if i.threads.Has(threadID) {
		return
	}
	names, err := i.d.Memory.GetSkills(ctx, threadID)
	if err != nil {
		logger.FromContext(ctx).Warn("could not read stored playbooks — reselecting: " + err.Error())
		names = nil
	}
	if known := skills.ResolveSkillNames(i.d.Skills, names); len(known) > 0 {
		i.threads.Set(threadID, known)
		var ns []string
		for _, k := range known {
			ns = append(ns, k.Name)
		}
		logger.FromContext(ctx).Info("playbooks restored from memory: " + strings.Join(ns, ", "))
	}
}

// persistSkills stores the thread's playbook names so they live as long as its conversation. A lost
// write costs the next turn a reselection, never the run, so a failure is a warning; the write is
// bounded and detached from a cancelled run.
func (i *Investigator) persistSkills(ctx context.Context, threadID string, ss []*skills.Skill) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	names := make([]string, len(ss))
	for n, s := range ss {
		names[n] = s.Name
	}
	if err := i.d.Memory.SetSkills(wctx, threadID, names); err != nil {
		logger.FromContext(ctx).Warn("could not store playbooks: " + err.Error())
	}
}
