package gitops

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

// The overlay of a Flux-managed workload comes from Flux's own config (agent/gitops/overlay.ts): the
// HelmRelease CR carries kustomize.toolkit.fluxcd.io/{name,namespace} labels stamped by the Flux
// Kustomization that applied it, and that Kustomization's spec.path is the per-environment overlay
// ("./apps/dev/applications"). The reads go through the ctx's cluster.

// FluxHelmRelease and FluxKustomization are the CRD coordinates k8s_get_custom_resources takes.
var (
	FluxHelmRelease   = map[string]any{"group": "helm.toolkit.fluxcd.io", "version": "v2", "plural": "helmreleases"}
	FluxKustomization = map[string]any{"group": "kustomize.toolkit.fluxcd.io", "version": "v1", "plural": "kustomizations"}
)

var pathLead = regexp.MustCompile(`^\.?/+`)

// KustomizeRefOf is the Kustomization that applied a decoded HelmRelease object, from its labels.
func KustomizeRefOf(hr any) (sqsgitops.HelmRef, bool) {
	obj, _ := hr.(map[string]any)
	meta, _ := obj["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	name, _ := labels["kustomize.toolkit.fluxcd.io/name"].(string)
	ns, _ := labels["kustomize.toolkit.fluxcd.io/namespace"].(string)
	if name == "" || ns == "" {
		return sqsgitops.HelmRef{}, false
	}
	return sqsgitops.HelmRef{Name: name, Namespace: ns}, true
}

// FluxPathToPrefix turns a decoded Kustomization's spec.path ("./apps/dev/applications") into a
// repo-relative prefix ("apps/dev/applications"); ok=false when there is no usable path.
func FluxPathToPrefix(ks any) (string, bool) {
	obj, _ := ks.(map[string]any)
	spec, _ := obj["spec"].(map[string]any)
	path, _ := spec["path"].(string)
	p := strings.TrimRight(pathLead.ReplaceAllString(jsstr.Trim(path), ""), "/")
	return p, p != ""
}

func withArgs(base map[string]any, ref sqsgitops.HelmRef) map[string]any {
	a := map[string]any{"namespace": ref.Namespace, "name": ref.Name}
	for k, v := range base {
		a[k] = v
	}
	return a
}

// readFlux calls k8s_get_custom_resources and decodes the object; what is the log's label.
func readFlux(ctx context.Context, tools mcpclient.Tools, base map[string]any, ref sqsgitops.HelmRef, what, rbac string) (any, bool) {
	raw, err := tools.CallTool(ctx, "k8s_get_custom_resources", withArgs(base, ref))
	if err != nil {
		slog.InfoContext(ctx, fmt.Sprintf("remediation: overlay path auto-detect failed for %s/%s: %s", ref.Namespace, ref.Name, err))
		return nil, false
	}
	if strings.HasPrefix(raw, "Error:") {
		slog.InfoContext(ctx, fmt.Sprintf("remediation: overlay auto-detect: can't read %s %s/%s — %s (needs RBAC get on %s)", what, ref.Namespace, ref.Name, jsstr.Cut16(raw, 200), rbac))
		return nil, false
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		slog.InfoContext(ctx, fmt.Sprintf("remediation: overlay path auto-detect failed for %s/%s: %s", ref.Namespace, ref.Name, err))
		return nil, false
	}
	return v, true
}

// ResolveOverlayPath is the HelmRelease's overlay prefix on the ctx's cluster: HR → the Kustomization
// that applied it → its spec.path. ok=false is "could not tell", never an empty prefix to use.
func ResolveOverlayPath(ctx context.Context, tools mcpclient.Tools, hr sqsgitops.HelmRef) (string, bool) {
	hrObj, ok := readFlux(ctx, tools, FluxHelmRelease, hr, "HelmRelease", "helm.toolkit.fluxcd.io/helmreleases")
	if !ok {
		return "", false
	}
	ref, ok := KustomizeRefOf(hrObj)
	if !ok {
		slog.InfoContext(ctx, fmt.Sprintf("remediation: overlay auto-detect: HelmRelease %s/%s has no kustomize.toolkit.fluxcd.io labels", hr.Namespace, hr.Name))
		return "", false
	}
	ksObj, ok := readFlux(ctx, tools, FluxKustomization, ref, "Kustomization", "kustomize.toolkit.fluxcd.io/kustomizations")
	if !ok {
		return "", false
	}
	prefix, ok := FluxPathToPrefix(ksObj)
	if !ok {
		slog.InfoContext(ctx, fmt.Sprintf("remediation: overlay auto-detect: Kustomization %s/%s has no usable spec.path", ref.Namespace, ref.Name))
		return "", false
	}
	slog.InfoContext(ctx, fmt.Sprintf("remediation: overlay path auto-detected: %s (via Flux Kustomization %s/%s)", prefix, ref.Namespace, ref.Name))
	return prefix, true
}

// OverlayResolverFor is ResolveOverlayPath as the changes / onboarding source.
func OverlayResolverFor(tools mcpclient.Tools) changes.OverlayResolver {
	return func(ctx context.Context, hr sqsgitops.HelmRef) (string, bool) {
		return ResolveOverlayPath(ctx, tools, hr)
	}
}

// OverlayRefusal is the reason a GitOps request must not be sent, or "". Off the local cluster an
// unresolved overlay refuses: a request with no pathPrefix reaches the worker's whole-repo default,
// which is the LOCAL cluster's overlay, and HelmRelease names repeat across base, dev and stg. It
// fails CLOSED: only the registry's local cluster counts as local, so an unbound strict run
// (nothing bound on ctx) is non-local, as changes.CollectChanges treats it. Not strict = the
// single-cluster agent, untouched. TS overlayRefusal takes the cluster from ctx the same way.
func OverlayRefusal(ctx context.Context, reg cluster.Registry, hr sqsgitops.HelmRef, resolved bool) string {
	if resolved || !reg.Strict {
		return ""
	}
	name, bound, _ := cluster.Current(ctx)
	if bound && name == reg.Local {
		return ""
	}
	if !bound {
		name = "this cluster"
	}
	return fmt.Sprintf("GitOps changes for %s need its overlay path, and %s/%s's Flux Kustomization could not be read; a restart or a pod delete is still possible.", name, hr.Namespace, hr.Name)
}
