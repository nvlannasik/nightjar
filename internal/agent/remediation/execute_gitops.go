package remediation

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

const merge = "Review & merge to apply — Flux syncs after merge; nothing changes on the cluster until then."

var targetKeyRE = regexp.MustCompile(`^(?:[^:]+:)?[a-z0-9_]+:([^/:\s]+)/([^/\s]+)$`)

// targetOf parses `k8s_scale:ns/name`, or multi-cluster's `<cluster>:k8s_scale:ns/name`.
func targetOf(key string) (kind, ns, name string, ok bool) {
	m := targetKeyRE.FindStringSubmatch(key)
	if m == nil {
		return "", "", "", false
	}
	return "deployment", m[1], m[2], true
}

func kindName(kind string) string {
	switch strings.ToLower(kind) {
	case "statefulset":
		return "StatefulSet"
	case "daemonset":
		return "DaemonSet"
	}
	return "Deployment"
}

func helmRef(v any) sqsgitops.HelmRef {
	m, _ := v.(map[string]any)
	return sqsgitops.HelmRef{Name: jsOr(m["name"], ""), Namespace: jsOr(m["namespace"], "")}
}

func strOf(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func (r *Remediator) preflight(ctx context.Context, w *gitops.Workload, hr sqsgitops.HelmRef, prefix, container string, changes []sqsgitops.Change) []sqsgitops.Check {
	var reg cluster.Registry
	if r.Clusters != nil {
		reg = *r.Clusters
	}
	return gitops.PreflightChecks(ctx, gitops.PreflightDeps{Tools: r.Tools, Client: r.GitOps, Reg: reg, ImageExists: r.ImageExists, Now: r.now},
		gitops.PreflightCard{Workload: w, HelmRelease: hr, PathPrefix: prefix, Container: container, Changes: changes})
}

func (r *Remediator) failPR(ctx context.Context, id int64, what, label, reason string) ExecResult {
	cctx, cancel := cleanup(ctx)
	defer cancel()
	r.Store.Finish(cctx, id, false, reason)
	return ExecResult{Text: fmt.Sprintf("❌ *%s* — %s: %s", what, label, jsstr.Truncate(reason, 300))}
}

// executeGitOps is the approve path for a GitOps PR card: ask the worker to open the PR. It returns NO
// Target (nothing is live until the merge), only an AwaitApply when there is something readable to wait for.
func (r *Remediator) executeGitOps(ctx context.Context, id int64, approvedBy string, p map[string]any) ExecResult {
	label := "GitOps PR"
	if s, ok := p["summary"].(string); ok {
		label = s
	}
	if r.GitOps == nil {
		cctx, cancel := cleanup(ctx)
		defer cancel()
		r.Store.Finish(cctx, id, false, "gitops client not available")
		return ExecResult{Text: fmt.Sprintf("❌ *PR not opened* — %s: the GitOps PR client is not enabled on this agent.", label)}
	}
	if rev, _ := p["revert"].(bool); rev {
		return r.executeRevert(ctx, id, approvedBy, label, p)
	}
	hr, prefix, container := helmRef(p["helmRelease"]), strOf(p, "pathPrefix"), strOf(p, "container")
	changes, expectIn := changesOf(p)
	kind, ns, name, found := workloadOf(strOf(p, "workload"))
	if !found {
		kind, ns, name, found = targetOf(strOf(p, "target"))
	}
	var w *gitops.Workload
	if found {
		w = &gitops.Workload{Namespace: ns, Name: name}
	}
	checks := r.preflight(ctx, w, hr, prefix, container, changes)
	payload, err := gitops.OpenPR(context.WithoutCancel(ctx), r.GitOps, gitops.ChangeBody{HelmRelease: hr, Action: strOf(p, "action"), Container: container,
		Component: strOf(p, "component"), Changes: changes, PathPrefix: prefix, Incident: incident(p, checks)})
	switch {
	case err != nil:
		return r.failPR(ctx, id, "PR not opened", label, err.Error())
	case !payload.OK:
		return r.failPR(ctx, id, "PR not opened", label, payload.Reason)
	case payload.Op != sqsgitops.OpOpenPR:
		cctx, cancel := cleanup(ctx)
		defer cancel()
		r.Store.Finish(cctx, id, false, "unexpected worker response")
		return ExecResult{Text: fmt.Sprintf("❌ *PR not opened* — %s: unexpected worker response.", label)}
	}
	r.finishOK(ctx, id, payload.PRURL)
	var await *ApplyWatch
	if exp := ExpectFromChanges(expectIn, container); found && exp != nil {
		await = &ApplyWatch{Target: Target{Namespace: ns, Name: name, Kind: kindName(kind)}, Expect: *exp}
	}
	return ExecResult{Text: prOpened("GitOps PR opened", label, approvedBy, payload.PRURL, await, checks), AwaitApply: await}
}

func (r *Remediator) finishOK(ctx context.Context, id int64, result string) {
	cctx, cancel := cleanup(ctx)
	defer cancel()
	r.Store.Finish(cctx, id, true, result)
}

func incident(p map[string]any, checks []sqsgitops.Check) *sqsgitops.Incident {
	return &sqsgitops.Incident{Summary: strOf(p, "summary"), Checks: checks}
}

func prOpened(head, label, by, url string, await *ApplyWatch, checks []sqsgitops.Check) string {
	tail := ""
	if await != nil {
		tail = " Once it runs, I check whether it fixed the problem."
	}
	return fmt.Sprintf("✅ *%s* — %s (approved by %s)\n%s\n%s%s%s", head, label, Mention(by), url, merge, tail, gitops.PreflightNote(checks))
}

func (r *Remediator) executeRevert(ctx context.Context, id int64, approvedBy, label string, p map[string]any) ExecResult {
	hr, prefix := helmRef(p["helmRelease"]), strOf(p, "pathPrefix")
	_, ns, name, found := targetOf(strOf(p, "target"))
	var w *gitops.Workload
	if found {
		w = &gitops.Workload{Namespace: ns, Name: name}
	}
	checks := r.preflight(ctx, w, hr, prefix, "", nil)
	payload, err := gitops.RevertPR(context.WithoutCancel(ctx), r.GitOps, hr, strOf(p, "sha"), prefix, false, incident(p, checks))
	if err != nil {
		return r.failPR(ctx, id, "Revert PR not opened", label, err.Error())
	}
	if !payload.OK || payload.Op != sqsgitops.OpRevertPR || (payload.DryRun != nil && *payload.DryRun) {
		reason := "unexpected worker response"
		if !payload.OK {
			reason = payload.Reason
		}
		return r.failPR(ctx, id, "Revert PR not opened", label, reason)
	}
	r.finishOK(ctx, id, payload.PRURL)
	var await *ApplyWatch
	if exp := storedExpect(p["applyExpect"]); found && exp != nil {
		await = &ApplyWatch{Target: Target{Namespace: ns, Name: name, Kind: "Deployment"}, Expect: *exp}
	}
	return ExecResult{Text: prOpened("Revert PR opened", label, approvedBy, payload.PRURL, await, checks), AwaitApply: await}
}

// storedExpect reads a card's applyExpect; nil unless it names at least one field.
func storedExpect(v any) *ApplyExpectation {
	m, _ := v.(map[string]any)
	list, _ := m["fields"].([]any)
	var e ApplyExpectation
	for _, f := range list {
		fm, _ := f.(map[string]any)
		e.Fields = append(e.Fields, ExpectField{Field: jsOr(fm["field"], ""), Value: fm["value"]})
	}
	if len(e.Fields) == 0 {
		return nil
	}
	return &e
}

// changesOf reads a card's stored changes both ways: as the worker's request carries them, and as the
// apply-watch's expectation is derived from them.
func changesOf(p map[string]any) (changes []sqsgitops.Change, expect []Change) {
	list, _ := p["changes"].([]any)
	for _, e := range list {
		m, _ := e.(map[string]any)
		changes = append(changes, sqsgitops.Change{Field: jsOr(m["field"], ""), From: m["from"], To: m["to"]})
		expect = append(expect, Change{Field: jsOr(m["field"], ""), To: m["to"]})
	}
	return changes, expect
}
