package remediation

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/proposal"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// ProposeOptions is what the Slack layer knows about the request (TS proposeRemediation's opts).
// Thread is the Slack thread ("" = none: the correlation id on ctx stands in for the trace only, and
// the grounding gates then see no conversation); Offer is the `Agent offered:` object, if any.
type ProposeOptions struct {
	UserRequested bool
	Thread, Offer string
}

// Outcome is how a proposal ended: nil (TS null: nothing proposed, and nothing owed), Refused or Card.
type Outcome interface{ isOutcome() }

// Refused is a reason a human is owed: the model DID want to act, and there is no card.
type Refused struct{ Reason string }

// GitOpsCard is what the Slack card shows of a GitOps PR (TS gitOps): the file and key the PR changes,
// or for a revert the files and `revert <sha7>`. It is nil for a direct-patch card and for a Flux
// reconcile, which is no PR.
type GitOpsCard struct {
	Path, ValuesKey string
	HelmRelease     sqsgitops.HelmRef
}

// Card is a stored approval card. Proposal carries the summary the card shows (a PR's differs from the
// model's) and, for a drift, the action `flux_reconcile`.
type Card struct {
	ID            int64
	Proposal      gates.Proposal
	DryRunSummary string
	GitOps        *GitOpsCard
}

func (Refused) isOutcome() {}
func (Card) isOutcome()    {}

// proposeRun is one Propose call: the inputs every step reads.
type proposeRun struct {
	r        *Remediator
	incident *int64
	labels   map[string]string
	rca      string
	o        ProposeOptions
	// thread is the trace thread: o.Thread, else the correlation id on ctx ("" = none).
	thread string
}

// Propose turns an RCA into at most one stored approval card, or into a refusal with a reason (TS
// proposeRemediation). It re-enters the thread's cluster, opens a `proposal` trace run, asks the light
// route for ONE whitelisted action through the one gate chain, and then runs the checks that are facts
// about the world rather than about the model: the registered tool, the duplicate card, the mandatory
// dry-run, the stale-rollback check, and the GitOps branch the dry-run's preview selects. The error is
// a TS throw (the LLM, or a dry-run result the card cannot be built from); no card is stored then.
func (r *Remediator) Propose(ctx context.Context, incidentID *int64, labels map[string]string, rca string, o ProposeOptions) (out Outcome, err error) {
	thread := o.Thread
	if thread == "" {
		thread = logger.CorrelationID(ctx)
	}
	// Called from the Slack layer after the investigation returned, so outside its cluster: the proposal
	// re-enters the thread's (guard reads, dry-run and card all act there).
	if _, _, set := cluster.Current(ctx); r.Clusters != nil && r.Clusters.Strict && !set && thread != "" && r.ThreadCluster != nil {
		var bound *string
		if name, ok := r.ThreadCluster(ctx, thread); ok {
			bound = &name
		}
		ctx = cluster.WithCluster(ctx, bound)
	}
	ctx, end := trace.ProposalSpan(ctx, thread)
	defer func() { end(err) }() // deferred: a panic below still ends the span
	p := &proposeRun{r: r, incident: incidentID, labels: labels, rca: rca, o: o, thread: thread}
	return p.traced(ctx)
}

// traced is a run of its own under the thread, phase "proposal": the proposal's LLM call, its guard
// reads, the dry-run and every refusal land in one trace beside the RCA's. Replay reads this start.
func (p *proposeRun) traced(ctx context.Context) (Outcome, error) {
	if p.thread == "" {
		return p.run(ctx)
	}
	ctx = logger.WithCorrelationID(ctx, p.thread)
	var offer any
	if p.o.Offer != "" {
		offer = p.o.Offer
	}
	labels := p.labels
	if labels == nil {
		labels = map[string]string{}
	}
	p.r.Trace.Start(p.thread, map[string]any{
		"phase": "proposal", "issue": p.rca, "opts": map[string]any{"userRequested": p.o.UserRequested, "offer": offer},
		"labels": labels, "tools": p.r.toolDefs(ctx),
	})
	defer p.r.Trace.Finish(ctx, p.thread)
	out, err := p.run(ctx)
	if err == nil {
		p.r.Trace.End(p.thread, map[string]any{"answer": answerOf(out)})
	}
	return out, err
}

func answerOf(out Outcome) any {
	switch v := out.(type) {
	case Refused:
		return map[string]any{"refused": v.Reason}
	case Card:
		return map[string]any{"action": v.Proposal.Action, "summary": v.Proposal.Summary}
	}
	return nil
}

func (r *Remediator) toolDefs(ctx context.Context) []wire.ToolDefinition {
	defs, err := r.Tools.ListTools(ctx)
	if err != nil {
		logger.FromContext(ctx).Warn("[remediation] could not list the MCP tools", "error", err)
	}
	return defs
}

func (r *Remediator) hasTool(ctx context.Context, name string) bool {
	for _, t := range r.toolDefs(ctx) {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (p *proposeRun) run(ctx context.Context) (Outcome, error) {
	// write tools present at all? (server-side flag off = never propose)
	write := false
	for _, t := range p.r.toolDefs(ctx) {
		write = write || strings.HasPrefix(t.Description, "[WRITE]")
	}
	if !write {
		return nil, nil
	}
	prop, out, err := p.ask(ctx)
	if prop == nil {
		return out, err
	}
	if out := p.duplicate(ctx, *prop); out != nil {
		return out, nil
	}
	// Mandatory dry-run before any card: it validates the target AND exercises the MCP server's
	// namespace guardrails with zero side effects.
	dry, out, err := p.dryRun(ctx, *prop)
	if out != nil || err != nil {
		return out, err
	}
	// After the dry-run, never inside the chain: its `fromRevision` is the one piece of LIVE evidence.
	if prop.Action == "k8s_rollout_undo" {
		if stale := gates.StaleRollbackRefusal(*prop, p.r.Timeline(ctx, p.o.Thread), dry); stale != "" {
			logger.FromContext(ctx).Info("[remediation] rollback refused for " + prop.Summary + ": " + jsstr.Truncate(stale, 200))
			p.r.Trace.Gate(ctx, p.thread, "remediation-rollback", "refused", stale, nil)
			return Refused{stale}, nil
		}
	}
	// A Flux HelmRelease-managed workload returns a structured PR preview, not a direct-patch
	// validation: the GitOps flow stores the card instead.
	if pv := gitops.ParsePreview(dry); pv != nil {
		if pv.Action == "rollback" {
			return p.revertPR(ctx, *prop, pv)
		}
		return p.gitopsPR(ctx, *prop, pv)
	}
	return p.direct(ctx, *prop, dry)
}

// ask is the model's proposal through the gate chain, and the check that its action is a tool the
// server registered. A nil proposal carries the terminal outcome (nil when there is none to owe).
func (p *proposeRun) ask(ctx context.Context) (*gates.Proposal, Outcome, error) {
	log := logger.FromContext(ctx)
	prop, raw, refused, err := proposal.WithRetry(ctx, p.labels, p.rca, p.chat, p.refuse)
	if err != nil {
		return nil, nil, err
	}
	if prop == nil {
		// A refusal the re-ask could not get past: the model DID want to act, and the human deserves to
		// know why there is no card.
		if refused != "" {
			return nil, Refused{refused}, nil
		}
		log.Info("[remediation] no actionable proposal from model: " + jsstr.Truncate(raw, 200))
		return nil, nil, nil
	}
	if strings.Contains(raw, "\n[re-ask] ") {
		log.Info("[remediation] refusal re-asked; the model revised to " + prop.Summary)
	}
	if !p.r.hasTool(ctx, prop.Action) {
		log.Info("[remediation] proposed action " + prop.Action + " is not registered on the MCP server")
		return nil, nil, nil
	}
	return prop, nil, nil
}

// chat is the one LLM round-trip: the light route (a constrained transform of an RCA that exists, not an
// investigation), no tools, usage recorded with NO thread ("never invent one"). Safe to downgrade
// because nothing downstream trusts the text: Parse rejects anything off-shape, the action must be a
// registered tool, the dry-run exercises the server's guardrails and a human still approves.
func (p *proposeRun) chat(ctx context.Context, prompt string) (string, error) {
	resp, err := p.r.LLM.Chat(llm.WithRoute(ctx, llm.RouteLight), []wire.Message{{Role: "user", Content: wire.Content{Text: prompt}}}, nil, proposal.System)
	if err != nil {
		return "", err
	}
	if p.r.Usage != nil && resp.Usage != nil {
		p.r.Usage.Record(ctx, usage.Row{Backend: resp.Backend, Route: resp.Route, Model: resp.Model, Usage: *resp.Usage})
	}
	return loop.ExtractText(resp.Content), nil
}

// refuse is the gate chain, and the one trace line a refusal gets.
func (p *proposeRun) refuse(ctx context.Context, prop gates.Proposal) *proposal.Refusal {
	f := p.r.RefusalFor(ctx, prop, RefusalContext{UserRequested: p.o.UserRequested, Thread: p.o.Thread, Offer: p.o.Offer, Labels: p.labels, RCA: p.rca})
	if f != nil {
		p.r.RecordRefusal(ctx, p.thread, prop, f)
	}
	return f
}

// duplicate: one pending card per action+target, across incidents. Not in the chain: it is a fact about
// the store, and no re-ask can change it. A store error reads as no card, as TS.
func (p *proposeRun) duplicate(ctx context.Context, prop gates.Proposal) Outcome {
	id, found, err := p.r.Store.PendingFor(ctx, p.target(ctx, prop.Action, prop.Namespace, prop.Name))
	if err != nil || !found {
		return nil
	}
	logger.FromContext(ctx).Info(fmt.Sprintf("[remediation] duplicate of pending card %d: %s", id, prop.Summary))
	return Refused{fmt.Sprintf("An approval card for this exact action on `%s/%s` is already waiting (remediation %d). Approve or reject that one — a second card is the same decision twice.", prop.Namespace, prop.Name, id)}
}

func (p *proposeRun) target(ctx context.Context, action, namespace, name string) string {
	return gates.TargetKey(action, namespace, name, p.r.KeyCluster(ctx))
}

// dryRun calls the action with dry_run. An `Error:` answer is a refusal (the server's reason, prefix
// stripped); an error from the call itself is TS's throw.
func (p *proposeRun) dryRun(ctx context.Context, prop gates.Proposal) (string, Outcome, error) {
	params := maps.Clone(prop.ToolParams)
	if params == nil {
		params = map[string]any{}
	}
	params["dry_run"] = true
	dry, err := p.r.Tools.CallTool(ctx, prop.Action, params)
	if err != nil {
		return "", nil, fmt.Errorf("dry-run %s: %w", prop.Action, err)
	}
	if !strings.HasPrefix(dry, "Error:") {
		return dry, nil, nil
	}
	logger.FromContext(ctx).Info("[remediation] dry-run refused for " + prop.Summary + ": " + jsstr.Truncate(dry, 200))
	p.r.Trace.Gate(ctx, p.thread, "dry-run", "failed", jsstr.Truncate(dry, 300), nil)
	return "", Refused{stripError(dry)}, nil
}

// stripError is `.replace(/^Error:\s*/, "")`.
func stripError(s string) string {
	return strings.TrimLeftFunc(strings.TrimPrefix(s, "Error:"), jsstr.IsSpace)
}

// direct stores a direct-patch card: the exact tool params plus the display fields, which execution
// replays verbatim. A rollback pins `from_revision`, the live revision the dry-run saw: the MCP patch
// tests it first, so an approve after the Deployment moved fails instead of undoing a revision the
// approver never saw. Fails closed when the dry-run did not say.
func (p *proposeRun) direct(ctx context.Context, prop gates.Proposal, dry string) (Outcome, error) {
	params := maps.Clone(prop.ToolParams)
	summary := jsstr.Truncate(dry, 400)
	if prop.Action == "k8s_rollout_undo" {
		from, ok := gates.RolloutFromRevision(dry)
		if !ok {
			return Refused{fmt.Sprintf("the rollback dry-run for `%s/%s` did not report the live revision, so the approval cannot be pinned to it — re-investigate", prop.Namespace, prop.Name)}, nil
		}
		// Built before the card is stored: a dry-run the card cannot be built from leaves no orphan row.
		s, err := gates.RollbackDryRunSummary(dry)
		if err != nil {
			return nil, fmt.Errorf("rollback dry-run summary: %w", err)
		}
		summary = s
		params["from_revision"] = float64(from)
	}
	params["target"] = p.target(ctx, prop.Action, prop.Namespace, prop.Name)
	params["reason"] = prop.Reason
	params["summary"] = prop.Summary
	id, ok := p.store(ctx, "", prop.Action, params)
	if !ok {
		return nil, nil
	}
	return Card{ID: id, Proposal: prop, DryRunSummary: summary}, nil
}

// store inserts the card on the ambient cluster (NULL = the local one). label names the kind in the
// log ("" for a direct card, "gitops", "revert", "flux_reconcile"); ok=false is TS's null, not a refusal.
func (p *proposeRun) store(ctx context.Context, label, action string, params map[string]any) (int64, bool) {
	cl, _, _ := cluster.Current(ctx)
	id, res := p.r.Store.Propose(ctx, p.incident, action, params, cl)
	if res == ProposeStored {
		return id, true
	}
	why := "store failure"
	if res == ProposeDuplicate {
		why = "an active card already exists for this incident"
	}
	if label != "" {
		label += " "
	}
	logger.FromContext(ctx).Info("[remediation] " + label + "not stored: " + why)
	return 0, false
}
