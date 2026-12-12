package remediation

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// revertPR is a rollback on a Flux-managed Deployment: the cluster patch would be reverted by Flux, so
// the undo is a revert PR of the commit the change timeline names (PickRevertCommit — never a sha from
// the model). Dry-run first, so the card shows the diff and an unclean revert never posts.
func (p *proposeRun) revertPR(ctx context.Context, prop gates.Proposal, pv *gitops.Preview) (Outcome, error) {
	if p.r.GitOps == nil {
		return Refused{pv.Message + gitopsOff}, nil
	}
	// Checked BEFORE the timeline/commit read below: on a non-local cluster whose overlay never resolved,
	// the change timeline refused that HelmRelease's git history, so `commits` is empty for it not
	// because there is nothing to revert but because the agent couldn't read the overlay to ask.
	prefix, blocked := p.overlay(ctx, pv.HelmRelease)
	if blocked != nil {
		return blocked, nil
	}
	// The commit behind the broken rollout landed BEFORE it. A newer commit to the same release means
	// the repo moved on since — reverting either one is a guess, so refuse.
	tl := p.r.Timeline(ctx, p.o.Thread)
	var broke *changes.Change
	if tl != nil {
		if sc := gates.SpecChangesOf(tl, prop.Name); len(sc) > 0 {
			broke = &sc[0]
		}
	}
	if broke != nil {
		if newer := newerCommit(tl, pv.HelmRelease.Name, broke.At); newer != nil {
			return Refused{fmt.Sprintf("the GitOps repo moved past the rollout that broke `%s/%s` (commit %s at %s is newer than revision %s) — re-investigate before reverting",
				prop.Namespace, prop.Name, sha7(newer.SHA), newer.At, broke.Revision)}, nil
		}
	}
	var commit changes.Commit
	found := false
	if broke != nil {
		commit, found = gitops.PickRevertCommit(tl, pv.HelmRelease.Name, broke.At)
	}
	if !found {
		return Refused{fmt.Sprintf("`%s/%s` is managed by Flux HelmRelease `%s`, and the change timeline holds no Git commit for it — there is nothing to revert. If its values changed with no commit, the cluster drifted from Git; reconcile instead.",
			prop.Namespace, prop.Name, pv.HelmRelease.Name)}, nil
	}
	log := logger.FromContext(ctx)
	payload, err := gitops.RevertPR(ctx, p.r.GitOps, pv.HelmRelease, commit.SHA, prefix, true, nil)
	if err != nil {
		return Refused{"couldn't prepare the revert PR: " + err.Error()}, nil
	}
	if !payload.OK {
		log.Info("[remediation] revert_pr dry-run refused: " + payload.Reason)
		return Refused{payload.Reason}, nil
	}
	if payload.Op != "revert_pr" || payload.DryRun == nil || !*payload.DryRun {
		return nil, nil // defensive: wrong op from the worker
	}
	summary := fmt.Sprintf("open a revert PR for `%s` %s (`%s`) — undoes the change behind %s", sha7(commit.SHA), commit.Message, strings.Join(payload.Paths, "`, `"), prop.Summary)
	params := map[string]any{
		"gitops": true, "revert": true, "helmRelease": pv.HelmRelease, "sha": commit.SHA,
		"target": p.target(ctx, prop.Action, prop.Namespace, prop.Name),
		"reason": prop.Reason, "summary": summary,
	}
	setIf(params, "pathPrefix", prefix)
	// What the workload runs again once the revert is applied: the broken rollout's diff, at its `from`
	// side — known only now, from the timeline, so stored with the card.
	if exp := ExpectFromRevert(diffEntries(broke.Diff)); exp != nil {
		params["applyExpect"] = exp
	}
	id, ok := p.store(ctx, "revert", prop.Action, params)
	if !ok {
		return nil, nil
	}
	prop.Summary = summary
	return Card{ID: id, Proposal: prop, DryRunSummary: payload.Diff,
		GitOps: &GitOpsCard{Path: strings.Join(payload.Paths, ", "), ValuesKey: "revert " + sha7(commit.SHA), HelmRelease: pv.HelmRelease}}, nil
}

// newerCommit is the first commit to the release dated after the broken rollout; unparsable times never match.
func newerCommit(tl *changes.ChangeTimeline, release, at string) *changes.Commit {
	bat, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil
	}
	for i, c := range tl.Commits {
		if cat, err := time.Parse(time.RFC3339Nano, c.At); c.HelmRelease == release && err == nil && cat.After(bat) {
			return &tl.Commits[i]
		}
	}
	return nil
}

func sha7(sha string) string { return sha[:min(7, len(sha))] }

func diffEntries(ds []changes.Diff) []DiffEntry {
	out := make([]DiffEntry, len(ds))
	for i, d := range ds {
		out[i] = DiffEntry{Field: d.Field, From: d.From}
	}
	return out
}
