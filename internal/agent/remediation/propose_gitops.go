package remediation

import (
	"context"
	"fmt"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

const gitopsOff = " (GitOps PR remediation is not enabled on the agent — set GITOPS_REMEDIATION_ENABLED=true)"

// overlay is the HelmRelease's overlay prefix on the ctx's cluster, or the refusal. Off the local
// cluster an unresolved overlay never reaches the worker: a request with no pathPrefix lands on its
// whole-repo default, which is the LOCAL cluster's overlay (Review Focus 2). The local cluster keeps
// the worker fallback (prefix "" is omitted from the request).
func (p *proposeRun) overlay(ctx context.Context, hr sqsgitops.HelmRef) (string, Outcome) {
	prefix, ok := gitops.ResolveOverlayPath(ctx, p.r.Tools, hr)
	var reg cluster.Registry
	if p.r.Clusters != nil {
		reg = *p.r.Clusters
	}
	if blocked := gitops.OverlayRefusal(ctx, reg, hr, ok); blocked != "" {
		return "", Refused{blocked}
	}
	return prefix, nil
}

// gitopsPR asks the worker (dry_run → diff) to prepare the PR, then stores a PR-flavoured card so the
// approve path opens it (TS proposeGitOpsPr). A drift becomes a Flux reconcile, not a PR.
func (p *proposeRun) gitopsPR(ctx context.Context, prop gates.Proposal, pv *gitops.Preview) (Outcome, error) {
	if p.r.GitOps == nil {
		return Refused{pv.Message + gitopsOff}, nil
	}
	prefix, blocked := p.overlay(ctx, pv.HelmRelease)
	if blocked != nil {
		return blocked, nil
	}
	log := logger.FromContext(ctx)
	payload, err := gitops.DryRun(ctx, p.r.GitOps, gitops.ChangeBody{HelmRelease: pv.HelmRelease, Action: pv.Action, Container: pv.Container,
		Component: pv.Component, Changes: pv.Changes, PathPrefix: prefix})
	if err != nil {
		log.Error("[remediation] gitops dry-run failed: " + err.Error())
		return Refused{"couldn't prepare the GitOps PR: " + err.Error()}, nil
	}
	if !payload.OK {
		// Drift is a finding, not a refusal: the repo DOES declare this key, the cluster just isn't
		// running it. A PR would write a value nobody declared; the repo is the source of truth.
		if payload.Drift != nil {
			return p.fluxReconcile(ctx, prop, pv, *payload.Drift)
		}
		log.Info("[remediation] gitops dry-run refused: " + payload.Reason)
		return Refused{payload.Reason}, nil
	}
	if payload.Op != sqsgitops.OpDryRun {
		return nil, nil // defensive: the worker returned the wrong op
	}
	summary := fmt.Sprintf("open a GitOps PR — %s (`%s` in `%s`)", prop.Summary, payload.ValuesKey, payload.Path)
	params := map[string]any{
		"gitops": true, "helmRelease": pv.HelmRelease, "action": pv.Action, "changes": pv.Changes,
		"path": payload.Path, "valuesKey": payload.ValuesKey,
		"target":   p.target(ctx, prop.Action, prop.Namespace, prop.Name),
		"workload": pv.Workload, // kind/namespace/name: what the apply-watch reads once the PR is open
		"reason":   prop.Reason, "summary": summary,
	}
	setIf(params, "container", pv.Container)
	setIf(params, "component", pv.Component)
	setIf(params, "pathPrefix", prefix) // replay the same overlay scope on open_pr
	id, ok := p.store(ctx, "gitops", prop.Action, params)
	if !ok {
		return nil, nil
	}
	prop.Summary = summary
	return Card{ID: id, Proposal: prop, DryRunSummary: payload.Diff,
		GitOps: &GitOpsCard{Path: payload.Path, ValuesKey: payload.ValuesKey, HelmRelease: pv.HelmRelease}}, nil
}

func setIf(m map[string]any, k, v string) {
	if v != "" {
		m[k] = v
	}
}

// fluxReconcile: the cluster drifted from Git (someone patched it directly). Propose a Flux reconcile:
// it restores what the repo declares instead of encoding the drifted value. Same approval card as
// everything else — a human still decides, because the drifted value is occasionally the intended one
// (in which case they want a PR, not a reconcile).
func (p *proposeRun) fluxReconcile(ctx context.Context, prop gates.Proposal, pv *gitops.Preview, d sqsgitops.Drift) (Outcome, error) {
	kind, ns, name, ok := workloadOf(pv.Workload)
	if !ok {
		return Refused{fmt.Sprintf("cluster/GitOps drift detected but the workload reference `%s` could not be parsed.", pv.Workload)}, nil
	}
	hr := pv.HelmRelease
	// an older MCP server won't have the tool — say so instead of proposing a dead action
	if !p.r.hasTool(ctx, "flux_reconcile") {
		return Refused{fmt.Sprintf("cluster/GitOps drift: `%s` is `%s` in `%s` but the cluster runs `%s`. Run `flux reconcile helmrelease %s/%s --force` to restore the declared state (the agent's flux_reconcile tool is not available on this MCP server).",
			d.ValuesKey, d.GitValue, d.Path, d.ClusterValue, hr.Namespace, hr.Name)}, nil
	}
	toolParams := map[string]any{"namespace": ns, "name": name, "kind": kind}
	dryParams := map[string]any{"namespace": ns, "name": name, "kind": kind, "dry_run": true}
	log := logger.FromContext(ctx)
	dry, err := p.r.Tools.CallTool(ctx, "flux_reconcile", dryParams)
	if err != nil {
		return nil, fmt.Errorf("dry-run flux_reconcile: %w", err)
	}
	if strings.HasPrefix(dry, "Error:") {
		log.Info("[remediation] flux_reconcile dry-run refused: " + jsstr.Truncate(dry, 200))
		return Refused{stripError(dry)}, nil
	}
	summary := fmt.Sprintf("Flux reconcile `%s/%s` — restore `%s` to `%s` (cluster drifted to `%s`)", hr.Namespace, hr.Name, d.ValuesKey, d.GitValue, d.ClusterValue)
	log.Warn(fmt.Sprintf("[remediation] cluster/GitOps drift on %s: %s git=%s cluster=%s (%s) — proposing flux_reconcile", pv.Workload, d.ValuesKey, d.GitValue, d.ClusterValue, d.Path))
	params := map[string]any{
		"namespace": ns, "name": name, "kind": kind,
		"target":  p.target(ctx, "flux_reconcile", ns, name),
		"reason":  fmt.Sprintf("cluster drifted from the GitOps repo: %s is %s in %s, cluster is running %s", d.ValuesKey, d.GitValue, d.Path, d.ClusterValue),
		"summary": summary,
	}
	id, stored := p.store(ctx, "flux_reconcile", "flux_reconcile", params)
	if !stored {
		return nil, nil
	}
	prop.Action, prop.Namespace, prop.Name, prop.ToolParams, prop.Summary = "flux_reconcile", ns, name, toolParams, summary
	return Card{ID: id, Proposal: prop, DryRunSummary: jsstr.Truncate(dry, 400)}, nil
}

// workloadOf: "deployment/ns/name" (the MCP preview's workload reference) → its parts.
func workloadOf(ref string) (kind, namespace, name string, ok bool) {
	parts := strings.Split(ref, "/")
	if len(parts) < 3 || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	return parts[0], parts[1], strings.Join(parts[2:], "/"), true
}
