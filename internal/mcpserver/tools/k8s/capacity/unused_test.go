package capacity

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/pkg/response"
)

func shape(over func(*snapshot)) unusedResult {
	var s snapshot
	if over != nil {
		over(&s)
	}
	return shapeUnused(s, scanOpts{namespaces: 1, complete: true})
}

func found(out unusedResult, kind string) []string {
	names := []string{}
	for _, f := range out.Findings {
		if f.Kind == kind {
			names = append(names, f.Name)
		}
	}
	return names
}

func eq(t *testing.T, got []string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") || (got == nil) != (want == nil) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func specWith(f func(*corev1.PodSpec)) podSpecAt {
	var s corev1.PodSpec
	f(&s)
	return podSpecAt{namespace: "app", spec: s}
}

func TestAConfigMapOnlyAScaledToZeroTemplateReferencesIsNotUnused(t *testing.T) {
	// no pod exists to hold this reference, and reporting it would delete live config
	out := shape(func(s *snapshot) {
		s.podSpecs = []podSpecAt{specWith(func(p *corev1.PodSpec) {
			p.Volumes = []corev1.Volume{{VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "app-config"}}}}}
		})}
		s.configMaps = []meta{{Namespace: "app", Name: "app-config"}}
		s.workloads = []workloadLike{{meta: meta{Namespace: "app", Name: "api"}, Kind: "Deployment", Replicas: 0}}
	})
	eq(t, found(out, "ConfigMap"))
	eq(t, found(out, "Deployment"), "api")
}

func TestReferencesAreFoundThroughEnvFromProjectedVolumesAndImagePullSecrets(t *testing.T) {
	refs := collectRefs([]podSpecAt{specWith(func(p *corev1.PodSpec) {
		p.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}}
		p.Volumes = []corev1.Volume{{VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
			{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}}},
			{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "tok"}}},
		}}}}}
		p.Containers = []corev1.Container{{
			EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "env-cm"}}}},
			Env:     []corev1.EnvVar{{ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "db-pw"}}}}},
		}}
	})})
	eq(t, sorted(refs.configMaps), "app/ca", "app/env-cm")
	eq(t, sorted(refs.secrets), "app/db-pw", "app/regcred", "app/tok")
}

func sorted(set map[string]struct{}) []string {
	out := []string{}
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestManagedObjectsAreSkipped(t *testing.T) {
	out := shape(func(s *snapshot) {
		s.configMaps = []meta{{Namespace: "app", Name: "kube-root-ca.crt"}}
		s.secrets = []secretLike{
			{meta: meta{Namespace: "app", Name: "sh.helm.release.v1.api.v3"}, Type: "helm.sh/release.v1"},
			{meta: meta{Namespace: "app", Name: "api-token-x"}, Type: "kubernetes.io/service-account-token"},
			{meta: meta{Namespace: "app", Name: "stale-key"}, Type: "Opaque"},
		}
		s.serviceAccounts = []saLike{{meta: meta{Namespace: "app", Name: "default"}}}
	})
	eq(t, found(out, "ConfigMap"))
	eq(t, found(out, "Secret"), "stale-key")
	eq(t, found(out, "ServiceAccount"))
}

func TestASecretKeptAliveByAServiceAccountOrAnIngressTLSBlockIsNotUnused(t *testing.T) {
	out := shape(func(s *snapshot) {
		s.secrets = []secretLike{{meta: meta{Namespace: "app", Name: "regcred"}, Type: "Opaque"}, {meta: meta{Namespace: "app", Name: "tls-cert"}, Type: "kubernetes.io/tls"}}
		s.serviceAccounts = []saLike{{meta: meta{Namespace: "app", Name: "runner"}, ImagePullSecrets: []string{"regcred"}}}
		s.podSpecs = []podSpecAt{specWith(func(p *corev1.PodSpec) { p.ServiceAccountName = "runner" })}
		s.ingressSecrets = []string{"app/tls-cert"}
	})
	eq(t, found(out, "Secret"))
	eq(t, found(out, "ServiceAccount"))
}

func TestExternalNameServicesAndDefaultKubernetesNeverCountAsEndpointLess(t *testing.T) {
	out := shape(func(s *snapshot) {
		s.services = []serviceLike{
			{meta: meta{Namespace: "app", Name: "db-alias"}, Type: "ExternalName"},
			{meta: meta{Namespace: "default", Name: "kubernetes"}, Type: "ClusterIP"},
			{meta: meta{Namespace: "app", Name: "orders"}, Type: "ClusterIP"},
			{meta: meta{Namespace: "app", Name: "cart"}, Type: "ClusterIP", Addresses: 3},
		}
	})
	eq(t, found(out, "Service"), "orders")
}

func TestAnIncompleteScanSaysSoInTheNote(t *testing.T) {
	out := shapeUnused(snapshot{}, scanOpts{namespaces: 4, complete: false})
	if out.Scanned.Complete || !strings.Contains(out.Note, "SCAN INCOMPLETE") {
		t.Errorf("%+v", out.Scanned)
	}
}

func TestAnOwnerReferenceAloneKeepsAnObjectOutOfTheReport(t *testing.T) {
	out := shape(func(s *snapshot) {
		s.secrets = []secretLike{{meta: meta{Namespace: "app", Name: "api-tls", Owner: "Certificate/api-tls"}, Type: "kubernetes.io/tls"}}
		s.configMaps = []meta{{Namespace: "app", Name: "leftover"}}
	})
	eq(t, found(out, "Secret"))
	eq(t, found(out, "ConfigMap"), "leftover")
	if out.CrossCheck != nil {
		t.Error("cross-check ran")
	}
}

func TestANameACustomResourceMentionsIsDroppedAndTheCRThatSavedItIsNamed(t *testing.T) {
	findings := collectFindings(snapshot{configMaps: []meta{{Namespace: "app", Name: "grafana-dashboard"}, {Namespace: "app", Name: "real-leftover"}}})
	mentions := mentionedNames(
		[]crDoc{{namespace: "app", source: "grafanadashboards.grafana.integreatly.org/app/home", obj: map[string]any{"spec": map[string]any{"configMapRef": map[string]any{"name": "grafana-dashboard"}}}}},
		map[string]map[string]struct{}{"app": {"grafana-dashboard": {}, "real-leftover": {}}}, map[string]string{})
	out := assembleUnused(findings, assembleOpts{namespaces: 1, complete: true, crossCheck: &crossCheck{enabled: true, crdsScanned: 12, mentions: mentions}})
	eq(t, found(out, "ConfigMap"), "real-leftover")
	if out.CrossCheck.SuppressedTotal != 1 || out.CrossCheck.Suppressed[0].KeptBy != "grafanadashboards.grafana.integreatly.org/app/home" || !strings.Contains(out.Note, "All 12 CRD kinds") {
		t.Errorf("%+v / %s", out.CrossCheck, out.Note)
	}
}

func TestAMentionOnlyCountsInItsOwnNamespaceUnlessTheCRIsClusterScoped(t *testing.T) {
	wanted := map[string]map[string]struct{}{"a": {"shared": {}}, "b": {"shared": {}}}
	scoped := mentionedNames([]crDoc{{namespace: "a", source: "x/a/one", obj: map[string]any{"ref": "shared"}}}, wanted, map[string]string{})
	if len(scoped) != 1 || scoped["a/shared"] == "" {
		t.Errorf("%v", scoped)
	}
	// A ClusterIssuer can name a Secret in any namespace, so the name is protected everywhere.
	cluster := mentionedNames([]crDoc{{source: "clusterissuers.cert-manager.io/ca", obj: map[string]any{"ref": "shared"}}}, wanted, map[string]string{})
	if len(cluster) != 2 || cluster["a/shared"] == "" || cluster["b/shared"] == "" {
		t.Errorf("%v", cluster)
	}
}

func TestNamesAreMatchedInMapKeysTooAndManagedFieldsIsNeverWalked(t *testing.T) {
	wanted := map[string]map[string]struct{}{"app": {"as-key": {}, "buried": {}}}
	obj := map[string]any{"spec": map[string]any{"as-key": 1.0}, "metadata": map[string]any{"managedFields": []any{map[string]any{"f": "buried"}}}}
	out := mentionedNames([]crDoc{{namespace: "app", source: "x/app/one", obj: obj}}, wanted, map[string]string{})
	if len(out) != 1 || out["app/as-key"] == "" {
		t.Errorf("%v", out)
	}
}

func cmOnly(names ...meta) snapshot { return snapshot{configMaps: names} }

func TestAnUnreadableCRDDowngradesTheNote(t *testing.T) {
	out := assembleUnused(collectFindings(cmOnly(meta{Namespace: "app", Name: "leftover"})), assembleOpts{namespaces: 1, complete: true,
		crossCheck: &crossCheck{enabled: true, crdsScanned: 9, crdsUnreadable: []string{"volumes.longhorn.io"}}})
	if !strings.Contains(out.Note, "could NOT be read (RBAC): volumes.longhorn.io") || strings.Contains(out.Note, "All 9 CRD kinds") {
		t.Error(out.Note)
	}
}

func TestCrossCheckTurnedOffSaysTheListIsNotVerified(t *testing.T) {
	out := assembleUnused(collectFindings(cmOnly(meta{Namespace: "app", Name: "leftover"})), assembleOpts{namespaces: 1, complete: true, crossCheck: &crossCheck{}})
	if !strings.Contains(out.Note, "were NOT cross-checked") {
		t.Error(out.Note)
	}
}

func TestCrossCheckOnWithNoCandidatesSaysThereWasNothingToCheck(t *testing.T) {
	snap := snapshot{services: []serviceLike{{meta: meta{Namespace: "app", Name: "orders"}, Type: "ClusterIP"}}}
	out := assembleUnused(collectFindings(snap), assembleOpts{namespaces: 1, complete: true, crossCheck: &crossCheck{enabled: true}})
	if !regexp.MustCompile(`nothing\s+left for the custom-resource cross-check to disprove`).MatchString(out.Note) || strings.Contains(out.Note, "cross_check_crds is off") {
		t.Error(out.Note)
	}
	eq(t, found(out, "Service"), "orders") // a state claim, unaffected
}

func TestAFindingCarriesWhoDeclaredItAndWhenItWasCreated(t *testing.T) {
	out := assembleUnused(collectFindings(cmOnly(
		meta{Namespace: "app", Name: "from-flux", ManagedBy: k8s.ManagedFlux, CreatedAt: "2026-07-04T11:20:31.000Z"},
		meta{Namespace: "app", Name: "hand-applied", ManagedBy: k8s.ManagedNone, CreatedAt: "2026-02-14T02:11:00.000Z"},
	)), assembleOpts{namespaces: 1, complete: true})
	by := map[string]finding{}
	for _, f := range out.Findings {
		by[f.Name] = f
	}
	if by["from-flux"].ManagedBy != "flux" || by["hand-applied"].ManagedBy != "none" || by["hand-applied"].CreatedAt != "2026-02-14T02:11:00.000Z" {
		t.Errorf("%+v", by)
	}
}

func TestTheDeclaredUndeclaredSplitIsCountedOverEveryFindingNotJustTheShownOnes(t *testing.T) {
	var many []meta
	for i := range 20 {
		by := k8s.ManagedNone
		if i < 15 {
			by = k8s.ManagedFlux
		}
		many = append(many, meta{Namespace: "app", Name: fmt.Sprintf("cm-%02d", i), ManagedBy: by})
	}
	out := assembleUnused(collectFindings(cmOnly(many...)), assembleOpts{namespaces: 1, complete: true})
	if !out.Truncated || len(out.Findings) >= 20 || out.Provenance != (provenance{DeclaredInGit: 15, Undeclared: 5}) {
		t.Errorf("%v %d %+v", out.Truncated, len(out.Findings), out.Provenance)
	}
	if len(out.OrphanKeys) != 5 || out.OrphanKeys[0] != "app/ConfigMap/cm-15" {
		t.Errorf("%v", out.OrphanKeys)
	}
}

func TestAnObjectACustomResourceSavedIsNotCountedInEitherProvenanceBucket(t *testing.T) {
	out := assembleUnused(collectFindings(cmOnly(meta{Namespace: "app", Name: "saved-by-cr", ManagedBy: k8s.ManagedNone}, meta{Namespace: "app", Name: "real-leftover", ManagedBy: k8s.ManagedNone})),
		assembleOpts{namespaces: 1, complete: true, crossCheck: &crossCheck{enabled: true, crdsScanned: 3, mentions: map[string]string{"app/saved-by-cr": "widgets.example.com/app/w1"}}})
	if out.Provenance != (provenance{Undeclared: 1}) {
		t.Errorf("%+v", out.Provenance)
	}
}

func TestTheNoteExplainsWhatEachManagedByValueMeansForRemoval(t *testing.T) {
	out := assembleUnused(collectFindings(cmOnly(meta{Namespace: "app", Name: "x"})), assembleOpts{namespaces: 1, complete: true})
	for _, want := range []string{"Flux restores it on the next reconcile", "removal is a PR against the GitOps repo", "evidence the finding is wrong"} {
		if !strings.Contains(out.Note, want) {
			t.Errorf("note lacks %q", want)
		}
	}
}

// The agent's gate matches orphanKeys and the counts by exact text, and orphanKeys is LAST.
func TestUnusedKeyOrderAndEmptyShapes(t *testing.T) {
	b, err := response.Marshal(shape(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"scanned":{"namespaces":1,"complete":true},"checked":{"configMaps":0,"secrets":0,"persistentVolumeClaims":0,"serviceAccounts":0,"services":0,"workloads":0,"referenceSources":0},"unusedTotal":0,"counts":{},"provenance":{"declaredInGit":0,"undeclared":0},"findings":[],"truncated":false,"note":`
	if !strings.HasPrefix(string(b), want) || !strings.HasSuffix(string(b), `,"orphanKeys":[]}`) {
		t.Errorf("%s", b)
	}
}
