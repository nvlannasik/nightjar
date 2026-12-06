package write

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// helmReleaseVersion is the CRD's storage version, else the first served one: Flux's HelmRelease
// API version has moved over releases (v2beta1, v2beta2, v2), so none is pinned.
func helmReleaseVersion(ctx context.Context, rc rest.Interface) (string, error) {
	var crd struct {
		Spec struct {
			Versions []struct {
				Name    string `json:"name"`
				Served  bool   `json:"served"`
				Storage bool   `json:"storage"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := send(ctx, at(rc.Get(), "apis/apiextensions.k8s.io/v1", "", "customresourcedefinitions", "helmreleases.helm.toolkit.fluxcd.io"), &crd); err != nil {
		return "", err
	}
	for _, v := range crd.Spec.Versions {
		if v.Storage {
			return v.Name, nil
		}
	}
	for _, v := range crd.Spec.Versions {
		if v.Served {
			return v.Name, nil
		}
	}
	return "", &mcpserver.ValidationError{Msg: "the HelmRelease CRD reports no served version — is Flux's helm-controller installed?"}
}

type fluxResult struct {
	Action      string `json:"action"`
	Workload    string `json:"workload"`
	HelmRelease string `json:"helmRelease"`
	APIVersion  string `json:"apiVersion"`
	RequestedAt string `json:"requestedAt"`
	DryRun      bool   `json:"dryRun"`
	Result      string `json:"result"`
}

// fluxReconcile is the inverse of every other write tool: it introduces no new state, it forces
// Flux to re-apply the state the GitOps repo already declares, the fix when someone changed the
// cluster directly (drift). Restoring declared state is why it is NOT GitOps-refused.
//
// The allowlist is checked on the WORKLOAD's namespace, not the HelmRelease's: HelmReleases
// usually live in flux-system (permanently blocked), while the blast radius of a reconcile is
// whatever the release manages. The caller never names a HelmRelease: it comes from the
// workload's own Flux labels, so this cannot be aimed at an arbitrary release.
func (e env) fluxReconcile() mcpserver.Tool {
	return mcpserver.Def("flux_reconcile", func(ctx context.Context, a mcpserver.Args) (any, error) {
		var is issues
		is.str(a, "namespace")
		is.str(a, "name")
		ns, name, kind, dry := a.Str("namespace"), a.Str("name"), kindOf(a), dryOf(a)
		if err := e.admit(is, ns); err != nil {
			return nil, err
		}
		label := workloadLabel(kind, ns, name)
		return e.run("Failed to reconcile "+label, func(rc rest.Interface) (any, error) {
			current, err := readWorkload(ctx, rc, kind, ns, name)
			if err != nil {
				return nil, err
			}
			hr, err := helmReleaseOf(k8s.GitOpsVerdictOf(current.Metadata.Labels, label), label)
			if err != nil {
				return nil, err
			}
			version, err := helmReleaseVersion(ctx, rc)
			if err != nil {
				return nil, err
			}
			at0 := e.isoNow()
			// requestedAt alone only re-evaluates the release; drift from a direct kubectl edit is reverted
			// by the forced helm upgrade forceAt triggers (`flux reconcile helmrelease --force` sets both).
			body := map[string]any{"metadata": map[string]any{"annotations": map[string]string{
				"reconcile.fluxcd.io/requestedAt": at0, "reconcile.fluxcd.io/forceAt": at0}}}
			// a custom resource takes no strategic-merge patch: a plain merge patch adds the annotations
			r := at(rc.Patch(types.MergePatchType), "apis/helm.toolkit.fluxcd.io/"+version, hr.Namespace, "helmreleases", hr.Name)
			if err := sendPatch(ctx, r, body, dry, nil); err != nil {
				return nil, err
			}
			out := fluxResult{"flux_reconcile", workloadID(kind, ns, name), hr.Namespace + "/" + hr.Name, "helm.toolkit.fluxcd.io/" + version, at0, dry,
				"reconcile requested — Flux re-applies the GitOps repo's declared state, reverting the in-cluster drift"}
			if dry {
				out.Result = "validated — the HelmRelease exists and the reconcile annotation is accepted (nothing was changed)"
			}
			return out, nil
		})
	})
}

// helmReleaseOf is the HelmRelease a workload's Flux labels name, or why there is none.
func helmReleaseOf(v k8s.GitOpsVerdict, label string) (*k8s.Ref, error) {
	if !v.Managed || v.Source != "flux-helmrelease" || v.HelmRelease == nil || v.HelmRelease.Name == "" {
		return nil, &mcpserver.ValidationError{Msg: label + " is not managed by a Flux HelmRelease — there is no declared state to reconcile it back to."}
	}
	if v.HelmRelease.Namespace == "" {
		return nil, &mcpserver.ValidationError{Msg: fmt.Sprintf("%s carries helm.toolkit.fluxcd.io/name=%s but no namespace label — cannot locate the HelmRelease.", label, v.HelmRelease.Name)}
	}
	return v.HelmRelease, nil
}
