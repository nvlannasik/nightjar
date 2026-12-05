package k8s

import (
	"errors"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Ports of guardrails.test.ts: every case there has a row here (names in the comments).

func wantErr(t *testing.T, err error, substr string) {
	t.Helper()
	var ve *mcpserver.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want ValidationError containing %q, got %v", substr, err)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Errorf("error %q does not contain %q", err.Error(), substr)
	}
}

func TestAllowedNamespace(t *testing.T) {
	// "protected namespaces are blocked even when allowlisted"
	for _, ns := range []string{"kube-system", "kube-public", "kube-node-lease", "flux-system"} {
		wantErr(t, Guard{Allowed: []string{ns}}.AllowedNamespace(ns), "protected and can never")
	}
	// "empty allowlist blocks everything with an explicit message"
	wantErr(t, Guard{}.AllowedNamespace("payment"), "ALLOWED_REMEDIATION_NAMESPACES is empty")
	// "namespaces outside the allowlist are blocked"
	err := Guard{Allowed: []string{"payment"}}.AllowedNamespace("orders")
	wantErr(t, err, `Namespace "orders" is not in ALLOWED_REMEDIATION_NAMESPACES (payment)`)
	// "allowlisted namespace passes"
	if err := (Guard{Allowed: []string{"payment", "orders"}}).AllowedNamespace("payment"); err != nil {
		t.Errorf("allowlisted namespace refused: %v", err)
	}
}

func TestScaleAllowed(t *testing.T) {
	g := Guard{MaxScaleDelta: 5}
	big := Guard{MaxScaleDelta: 100}
	// "scale-to-zero is always refused"; "zero stays blocked unless ... quarantine"
	wantErr(t, big.ScaleAllowed(3, 0, false), "Scaling to zero is blocked")
	// "the refusal names the evidence and the flag that would satisfy it"
	wantErr(t, big.ScaleAllowed(3, 0, false), "idleWorkloads")
	wantErr(t, big.ScaleAllowed(3, 0, false), "quarantine=true")
	if err := big.ScaleAllowed(3, 0, true); err != nil {
		t.Errorf("quarantine refused: %v", err)
	}
	// "scale delta beyond MAX_SCALE_DELTA is refused; within passes"
	wantErr(t, g.ScaleAllowed(2, 10, false), "exceeds MAX_SCALE_DELTA (5)")
	wantErr(t, g.ScaleAllowed(2, 10, false), "Replica change of 8 (2 → 10)")
	for _, c := range [][2]float64{{2, 6}, {6, 2}} {
		if err := g.ScaleAllowed(c[0], c[1], false); err != nil {
			t.Errorf("%v refused: %v", c, err)
		}
	}
	// "a quarantine still obeys MAX_SCALE_DELTA"
	wantErr(t, g.ScaleAllowed(20, 0, true), "exceeds MAX_SCALE_DELTA (5)")
	if err := g.ScaleAllowed(3, 0, true); err != nil {
		t.Errorf("small quarantine refused: %v", err)
	}
	// "quarantining something already at zero is refused"
	wantErr(t, big.ScaleAllowed(0, 0, true), "0 replicas already — nothing to quarantine")
	// "a negative or fractional replica target is refused before anything else"
	wantErr(t, big.ScaleAllowed(3, -1, true), "Replica target -1 is not a non-negative whole number")
	wantErr(t, big.ScaleAllowed(3, 1.5, false), "Replica target 1.5 is not a non-negative whole number")
	// "quarantine does not relax any other rule"
	wantErr(t, g.ScaleAllowed(1, 9, true), "exceeds MAX_SCALE_DELTA")
}

func TestGitOpsVerdict(t *testing.T) {
	const target = "deployment `ns/app`"
	// "Flux HelmRelease is PR-eligible and carries the HelmRelease identity"
	v := GitOpsVerdictOf(map[string]string{"helm.toolkit.fluxcd.io/name": "auth", "helm.toolkit.fluxcd.io/namespace": "dev-auth"}, target)
	if !v.Managed || !v.PREligible || v.Source != "flux-helmrelease" {
		t.Fatalf("verdict %+v", v)
	}
	if *v.HelmRelease != (Ref{Name: "auth", Namespace: "dev-auth"}) || !strings.Contains(v.RefuseMessage, "Pull Request") {
		t.Errorf("verdict %+v", v)
	}
	want := "deployment `ns/app` is managed by Flux HelmRelease `dev-auth/auth` — a direct change would be reverted on the next Flux reconcile. " +
		"It must be applied via a Pull Request to the GitOps repository (rollout_restart is still allowed)."
	if v.RefuseMessage != want {
		t.Errorf("message %q", v.RefuseMessage)
	}
	// "Kustomize and plain Helm are managed but NOT PR-eligible"
	ks := GitOpsVerdictOf(map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"}, target)
	if !ks.Managed || ks.PREligible || ks.Source != "flux-kustomization" || *ks.Kustomization != (Ref{Name: "apps", Namespace: "flux-system"}) ||
		!strings.Contains(ks.RefuseMessage, "Flux Kustomization `flux-system/apps`") {
		t.Errorf("kustomize verdict %+v", ks)
	}
	helm := GitOpsVerdictOf(map[string]string{"app.kubernetes.io/managed-by": "Helm"}, target)
	if !helm.Managed || helm.PREligible || helm.Source != "helm" || !strings.Contains(helm.RefuseMessage, "helm upgrade") {
		t.Errorf("helm verdict %+v", helm)
	}
	// "unmanaged workloads (and missing labels) are not managed"
	for _, l := range []map[string]string{{"app": "plain"}, nil, {"app.kubernetes.io/managed-by": "kubectl"}} {
		if GitOpsVerdictOf(l, target).Managed {
			t.Errorf("%v reported as managed", l)
		}
	}
}

func TestNewGuardReadsConfig(t *testing.T) {
	g := NewGuard(mcpserver.Config{AllowedNamespaces: []string{"a"}, MaxScaleDelta: 7, K8sListLimit: 9})
	if g.MaxScaleDelta != 7 || g.ListLimit != 9 || g.AllowedNamespace("a") != nil {
		t.Errorf("guard %+v", g)
	}
}

func TestNamespaceNamedRawInMessages(t *testing.T) {
	// TS interpolates "${namespace}" unescaped; %q would print a model-supplied quote as \"
	wantErr(t, Guard{Allowed: []string{"a"}}.AllowedNamespace(`we"ird`), `Namespace "we"ird" is not in`)
	wantErr(t, Guard{}.AllowedNamespace("kube-system"), `Namespace "kube-system" is protected`)
}
