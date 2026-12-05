package k8s

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Guard holds the server-side limits for write tools (guardrails.ts). They are enforced here:
// the MCP server holds the cluster credentials, the agent's own checks are only UX.
type Guard struct {
	Allowed       []string // ALLOWED_REMEDIATION_NAMESPACES
	MaxScaleDelta int      // MAX_SCALE_DELTA
	ListLimit     int      // K8S_LIST_LIMIT, the `limit` of the namespaced list reads
}

// NewGuard reads the limits from the configuration.
func NewGuard(cfg mcpserver.Config) Guard {
	return Guard{Allowed: cfg.AllowedNamespaces, MaxScaleDelta: cfg.MaxScaleDelta, ListLimit: cfg.K8sListLimit}
}

// alwaysBlocked may never be remediated, regardless of the allowlist.
var alwaysBlocked = []string{"kube-system", "kube-public", "kube-node-lease", "flux-system"}

func refuse(format string, a ...any) error {
	return &mcpserver.ValidationError{Msg: fmt.Sprintf(format, a...)}
}

// AllowedNamespace is assertNamespaceAllowed.
func (g Guard) AllowedNamespace(ns string) error {
	if slices.Contains(alwaysBlocked, ns) {
		return refuse("Namespace \"%s\" is protected and can never be targeted by write tools", ns)
	}
	if slices.Contains(g.Allowed, ns) {
		return nil
	}
	if len(g.Allowed) == 0 {
		return refuse("Write tools are enabled but ALLOWED_REMEDIATION_NAMESPACES is empty — every namespace is blocked until namespaces are explicitly allowed")
	}
	return refuse("Namespace \"%s\" is not in ALLOWED_REMEDIATION_NAMESPACES (%s)", ns, strings.Join(g.Allowed, ", "))
}

// num formats a number the way a JavaScript template literal does.
func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// ScaleAllowed is assertScaleAllowed: a bounded delta, and scale-to-zero only as an explicit
// quarantine (a reversible way to take a measured-idle workload offline). quarantine relaxes the
// zero block and nothing else: not the namespace allowlist, the dry run, the GitOps verdict or the
// delta.
func (g Guard) ScaleAllowed(current, target float64, quarantine bool) error {
	if target < 0 || target != math.Trunc(target) {
		return refuse("Replica target %s is not a non-negative whole number", num(target))
	}
	if target == 0 && !quarantine {
		return refuse("Scaling to zero is blocked — that is an outage, not a remediation. It is allowed only as a " +
			"reversible quarantine of a workload measured idle (k8s_recommend_resources -> idleWorkloads), " +
			"and then only with quarantine=true.")
	}
	if target == 0 && current == 0 {
		return refuse("%s replicas already — nothing to quarantine", num(current))
	}
	if delta := math.Abs(target - current); delta > float64(g.MaxScaleDelta) {
		return refuse("Replica change of %s (%s → %s) exceeds MAX_SCALE_DELTA (%d)", num(delta), num(current), num(target), g.MaxScaleDelta)
	}
	return nil
}

// Ref names a namespaced object.
type Ref struct{ Name, Namespace string }

// GitOpsVerdict says who owns a workload's spec. Flux reverts direct spec changes on its next
// reconcile, so a direct patch of a managed workload is a lie; only a Flux HelmRelease is eligible
// for the PR flow. rollout_restart / delete_pod are reconcile-safe and never ask.
type GitOpsVerdict struct {
	Managed       bool
	PREligible    bool   // true only for flux-helmrelease
	Source        string // flux-helmrelease | flux-kustomization | helm
	HelmRelease   *Ref
	Kustomization *Ref
	RefuseMessage string
}

// GitOpsVerdictOf is gitOpsVerdict (target is the sentence's subject, e.g. "deployment `ns/app`").
func GitOpsVerdictOf(labels map[string]string, target string) GitOpsVerdict {
	if name := labels["helm.toolkit.fluxcd.io/name"]; name != "" {
		ns := labels["helm.toolkit.fluxcd.io/namespace"]
		return GitOpsVerdict{Managed: true, PREligible: true, Source: "flux-helmrelease", HelmRelease: &Ref{name, ns},
			RefuseMessage: fmt.Sprintf("%s is managed by Flux HelmRelease `%s/%s` — a direct change would be reverted on the next Flux reconcile. "+
				"It must be applied via a Pull Request to the GitOps repository (rollout_restart is still allowed).", target, ns, name)}
	}
	if name := labels["kustomize.toolkit.fluxcd.io/name"]; name != "" {
		ns := labels["kustomize.toolkit.fluxcd.io/namespace"]
		return GitOpsVerdict{Managed: true, Source: "flux-kustomization", Kustomization: &Ref{name, ns},
			RefuseMessage: fmt.Sprintf("%s is managed by Flux Kustomization `%s/%s` — a direct change would be reverted on the next Flux reconcile. "+
				"Change it in the GitOps repository instead (rollout_restart is still allowed).", target, ns, name)}
	}
	if labels["app.kubernetes.io/managed-by"] == "Helm" {
		return GitOpsVerdict{Managed: true, Source: "helm",
			RefuseMessage: target + " is managed by Helm — a direct change would be lost on the next helm upgrade. Change the chart values instead (rollout_restart is still allowed)."}
	}
	return GitOpsVerdict{}
}
