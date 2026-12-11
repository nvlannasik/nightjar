package remediation

import (
	"context"
	"regexp"
	"slices"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// The I/O behind the gates. Each reader's failure direction is TS's: an unreadable tool refuses nothing
// (the replacement, no-op, kind and node reads), a missing thread refuses the grounding-by-measurement
// gates (quarantine, orphan, scale). A guard may add a refusal, never remove one.

// history is the thread's conversation, [] on a read error; nil thread = no conversation at all.
func (r *Remediator) history(ctx context.Context, thread string) []wire.Message {
	if thread == "" {
		return nil
	}
	h, err := r.Memory.Get(ctx, thread)
	if err != nil {
		return nil
	}
	return h
}

// threadEvidence is the thread's tool output for the grounding gates (guards.ObservedText, which
// lowercases exactly where TS observedText does), or nil when there is no thread at all.
func (r *Remediator) threadEvidence(ctx context.Context, thread string) *string {
	if thread == "" {
		return nil
	}
	s := guards.ObservedText(r.history(ctx, thread), "")
	return &s
}

func (r *Remediator) debug(ctx context.Context, msg string, err error) {
	logger.FromContext(ctx).Debug("[remediation] "+msg, "error", err)
}

// kindRefusalFor judges from the workload listings: the proposed kind's listing first and, when the name
// is there, nothing else (a recorded run replays unchanged); the other kinds only when it is not. A
// failed call is an unreadable listing, which refuses nothing.
func (r *Remediator) kindRefusalFor(ctx context.Context, p gates.Proposal) string {
	if !gates.WorkloadActions[p.Action] {
		return ""
	}
	ns, _ := p.ToolParams["namespace"].(string)
	name, _ := p.ToolParams["name"].(string)
	if ns == "" || name == "" {
		return ""
	}
	kind := kindOf(p)
	if gates.ListingForKind[kind] == "" {
		return ""
	}
	list := func(k string) string {
		out, err := r.Tools.CallTool(ctx, gates.ListingForKind[k], map[string]any{"namespace": ns})
		if err != nil {
			r.debug(ctx, "kind gate could not list "+k+"s in "+ns, err)
			return ""
		}
		return out
	}
	listings := map[string]string{kind: list(kind)}
	if holds, known := gates.HoldsWorkload(listings[kind], name); holds || !known {
		return ""
	}
	for _, k := range gates.Kinds {
		if k != kind {
			listings[k] = list(k)
		}
	}
	return gates.WrongKindRefusal(p.Action, p.ToolParams, listings)
}

func kindOf(p gates.Proposal) string {
	if k, ok := p.ToolParams["kind"].(string); ok {
		return k
	}
	return "deployment"
}

// nodeRefusalFor: one k8s_describe_node for a node action, the tool list for a VM one. Fails open.
func (r *Remediator) nodeRefusalFor(ctx context.Context, p gates.Proposal, userRequested bool) string {
	if p.Action == "vm_restart_service" {
		host, _ := p.ToolParams["host"].(string)
		var names []string
		if defs, err := r.Tools.ListTools(ctx); err == nil {
			for _, d := range defs {
				names = append(names, d.Name)
			}
		}
		nodes, _ := r.Tools.CallTool(ctx, "k8s_list_nodes", map[string]any{})
		isNode := host != "" && regexp.MustCompile(`"name"\s*:\s*"`+regexp.QuoteMeta(host)+`"`).MatchString(nodes)
		return gates.VMActionRefusal(p.Action, host, names, isNode)
	}
	if !slices.Contains([]string{"k8s_cordon", "k8s_uncordon", "k8s_drain"}, p.Action) {
		return ""
	}
	node, _ := p.ToolParams["node"].(string)
	if node == "" {
		return ""
	}
	raw, err := r.Tools.CallTool(ctx, "k8s_describe_node", map[string]any{"name": node})
	if err != nil {
		r.debug(ctx, "node gate could not read "+node, err)
		return ""
	}
	d, ok := gates.ParseNodeDetail(raw)
	if !ok {
		return ""
	}
	return gates.NodeActionRefusal(p.Action, node, d, userRequested)
}

// replacementOrRBAC is guardRefusalFor `?? rbacRestartRefusal`: the pod-list, no-op and recommend reads,
// then the RBAC-denial rule on the thread's evidence.
func (r *Remediator) replacementOrRBAC(ctx context.Context, p gates.Proposal, mentions string, evidence *string) string {
	if why := r.guardRefusalFor(ctx, p, mentions, evidence); why != "" {
		return why
	}
	ev := ""
	if evidence != nil {
		ev = *evidence
	}
	return gates.RBACRestartRefusal(p.Action, p.ToolParams, ev)
}

func (r *Remediator) guardRefusalFor(ctx context.Context, p gates.Proposal, mentions string, evidence *string) string {
	switch {
	case slices.Contains(gates.ReplacementActions, p.Action):
		return r.replacementRefusalFor(ctx, p, mentions)
	case p.Action == "k8s_set_image":
		return r.noOpImageRefusalFor(ctx, p)
	case p.Action == "k8s_set_resources":
		return r.noOpResourcesRefusalFor(ctx, p, evidence)
	}
	return ""
}

// replacementRefusalFor spends one k8s_list_pods call, only on the two actions that replace a pod with an
// identical one. Any failure lets the proposal through.
func (r *Remediator) replacementRefusalFor(ctx context.Context, p gates.Proposal, mentions string) string {
	ns, _ := p.ToolParams["namespace"].(string)
	if ns == "" {
		return ""
	}
	raw, err := r.Tools.CallTool(ctx, "k8s_list_pods", map[string]any{"namespace": ns})
	if err != nil {
		r.debug(ctx, "replacement guard could not list pods in "+ns, err)
		return ""
	}
	pods := gates.ParsePods(raw)
	if why := gates.ReplacementRefusal(p.Action, p.ToolParams, pods); why != "" {
		return why
	}
	if why := gates.HealthyTargetRefusal(p.Action, p.ToolParams, pods, mentions); why != "" {
		return why
	}
	// The claim is the root cause AND the proposal's own one-line reason.
	return gates.PassingProbeRefusal(p.Action, p.ToolParams, pods, mentions+"\n"+p.Reason)
}

// noOpImageRefusalFor: is this image change writing back the image already in the spec? One listing call
// chosen by the proposal's own kind; fails open.
func (r *Remediator) noOpImageRefusalFor(ctx context.Context, p gates.Proposal) string {
	ns, _ := p.ToolParams["namespace"].(string)
	tool := gates.ListingForKind[kindOf(p)]
	if ns == "" || tool == "" {
		return ""
	}
	raw, err := r.Tools.CallTool(ctx, tool, map[string]any{"namespace": ns})
	if err != nil {
		r.debug(ctx, "no-op guard could not list "+kindOf(p)+"s in "+ns, err)
		return ""
	}
	return gates.NoOpImageRefusal(p.Action, p.ToolParams, raw)
}

// noOpResourcesRefusalFor: one k8s_recommend_resources call narrowed to the workload, a READ tool on
// purpose. `evidence` feeds the OOMKill half. Fails open.
func (r *Remediator) noOpResourcesRefusalFor(ctx context.Context, p gates.Proposal, evidence *string) string {
	ns, _ := p.ToolParams["namespace"].(string)
	if ns == "" {
		return ""
	}
	raw, err := r.Tools.CallTool(ctx, "k8s_recommend_resources", map[string]any{"namespace": ns, "workload": p.Name})
	if err != nil {
		r.debug(ctx, "no-op resources guard could not read "+ns+"/"+p.Name, err)
		return ""
	}
	if why := gates.NoOpResourcesRefusal(p.Action, p.ToolParams, raw); why != "" {
		return why
	}
	ev := ""
	if evidence != nil {
		ev = *evidence
	}
	return gates.OOMShrinkRefusal(p.Action, p.ToolParams, raw, ev)
}

var userRequestRE = regexp.MustCompile(`^User request: ([\s\S]*?)\n\nAgent reply:`)

// imageRefusalFor: `rca` is the proposal context; on the mention path it opens with "User request:
// <text>", the only human-written part. The earlier mentions count too (a request held by the cluster
// question resumes on a reply that no longer names the image).
func (r *Remediator) imageRefusalFor(ctx context.Context, p gates.Proposal, thread, rca string) string {
	if p.Action != "k8s_set_image" {
		return ""
	}
	request := ""
	if m := userRequestRE.FindStringSubmatch(rca); m != nil {
		request = m[1]
	}
	hist := r.history(ctx, thread)
	return gates.UnseenImageRefusal(p, r.threadEvidence(ctx, thread), request+"\n"+gates.MentionedText(hist))
}
