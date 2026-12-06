package gitops

import (
	"context"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

func TestTagOf(t *testing.T) {
	for in, want := range map[string]string{
		"registry.k8s.io/ingress-nginx/controller:v1.15.1": "v1.15.1",
		"repo/app:v2@sha256:abc123":                        "v2",
		"nginx:latest":                                     "latest",
		"nginx":                                            "",
	} {
		got, ok := TagOf(in)
		if got != want || ok != (want != "") {
			t.Errorf("TagOf(%q) = %q, %v", in, got, ok)
		}
	}
}

func TestDeriveBasePrefix(t *testing.T) {
	for in, want := range map[string]string{
		"apps/dev/systems":       "apps/base/systems",
		"apps/prd/applications/": "apps/base/applications",
		"apps/base/systems":      "",
		"single":                 "",
	} {
		got, ok := DeriveBasePrefix(in)
		if got != want || ok != (want != "") {
			t.Errorf("DeriveBasePrefix(%q) = %q, %v", in, got, ok)
		}
	}
}

// Live 2026-10-09: a nested `name: "storefront"` in loadgen's values read as a second release.
func TestIsHelmReleaseFileMatchesMetadataNameOnly(t *testing.T) {
	loadgen := strings.Join([]string{
		"apiVersion: helm.toolkit.fluxcd.io/v2", "kind: HelmRelease", "metadata:", "  name: loadgen",
		"  namespace: flux-app", "spec:", "  values:", "    target:", `      name: "storefront"`,
	}, "\n")
	if !IsHelmReleaseFile(loadgen, "loadgen") || IsHelmReleaseFile(loadgen, "storefront") {
		t.Fatal("loadgen file must match loadgen only")
	}
	multi := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: storefront\n---\nkind: HelmRelease\nmetadata:\n  name: \"storefront\"\n"
	if !IsHelmReleaseFile(multi, "storefront") {
		t.Fatal("the HelmRelease is the second document")
	}
	if IsHelmReleaseFile("kind: ConfigMap\nmetadata:\n  name: storefront\n", "storefront") {
		t.Fatal("a ConfigMap named like the release is not the release")
	}
	if IsHelmReleaseFile("kind: HelmRelease\nmetadata: [\n", "x") {
		t.Fatal("an unparseable document is not a match")
	}
}

const headlampOverlay = "kind: HelmRelease\nmetadata:\n  name: headlamp\n  namespace: flux-system\nspec:\n  values:\n    image:\n      tag: v0.43.0"
const headlampBase = "kind: HelmRelease\nmetadata:\n  name: headlamp\n  namespace: flux-system\nspec:\n  values:\n    replicaCount: 1\n    resources:\n      limits:\n        memory: 512Mi"

func TestResolveSplitsOverlayAndBase(t *testing.T) {
	tree := newMemTree(
		RepoFile{"apps/dev/systems/headlamp/release.yaml", headlampOverlay},
		RepoFile{"apps/dev/systems/other/release.yaml", "kind: HelmRelease\nmetadata:\n  name: other"},
		RepoFile{"apps/base/systems/headlamp/release.yaml", headlampBase},
	)
	r, err := Resolve(context.Background(), tree, HelmRef{Name: "headlamp", Namespace: "flux-system"}, "apps/dev/systems")
	if err != nil || len(r.Overlay) != 1 || len(r.Base) != 1 || r.Base[0].Path != "apps/base/systems/headlamp/release.yaml" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestCandidatesNarrowsToReleaseLikeFilesElseAll(t *testing.T) {
	tree := newMemTree(RepoFile{"a/release.yaml", "x: 1"}, RepoFile{"a/values.yaml", "y: 1"}, RepoFile{"a/app-helmrelease.yml", "z: 1"})
	got, _ := Candidates(context.Background(), tree, "a")
	if len(got) != 2 {
		t.Fatalf("want the two release-like files, got %+v", got)
	}
	tree = newMemTree(RepoFile{"a/values.yaml", "y: 1"})
	if got, _ = Candidates(context.Background(), tree, "a"); len(got) != 1 {
		t.Fatalf("no release-like file: fall back to all YAML, got %+v", got)
	}
	if got, _ = Candidates(context.Background(), newMemTree(), "a"); got == nil {
		t.Fatal("an empty listing is an empty slice, not nil (nil means 'no base supplied')")
	}
}

// ResolveEdit retries against base when the overlay is silent, as handler.ts runGitOps does.
func TestResolveEditRetriesWithBaseFiles(t *testing.T) {
	tree := newMemTree(
		RepoFile{"apps/dev/systems/headlamp/release.yaml", headlampOverlay},
		RepoFile{"apps/base/systems/headlamp/release.yaml", headlampBase},
	)
	spec := ChangeSpec{Action: "scale", Changes: []sqsgitops.Change{{Field: "replicas", From: 1.0, To: 3.0}}}
	hr := HelmRef{Name: "headlamp", Namespace: "flux-system"}
	res, err := ResolveEdit(context.Background(), tree, hr, spec, "apps/dev/systems")
	if err != nil || !res.OK || !res.AddedFromBase || !strings.HasSuffix(res.NewContent, "\n    replicaCount: 3") {
		t.Fatalf("%+v %v", res, err)
	}
	lone := newMemTree(RepoFile{"apps/dev/systems/headlamp/release.yaml", headlampOverlay})
	noPrefix, _ := ResolveEdit(context.Background(), lone, hr, spec, "")
	if noPrefix.OK || !noPrefix.TryBase {
		t.Fatalf("without an overlay prefix there is no base to read: %+v", noPrefix)
	}
}

// Everything outside the inserted lines stays byte-for-byte: comments, odd spacing, no re-emit.
func TestBaseAddIsATextInsertion(t *testing.T) {
	overlay := "# top comment\nkind: HelmRelease\nmetadata:\n  name:   headlamp   # keep\nspec:\n  interval:    5m\n  values:\n    image: {tag: v1}  # flow stays\n\n# tail"
	res := Edit([]RepoFile{{"o.yaml", overlay}}, HelmRef{Name: "headlamp"},
		ChangeSpec{Action: "scale", Changes: []sqsgitops.Change{{Field: "replicas", From: 1.0, To: 2.0}}},
		[]RepoFile{{"b.yaml", headlampBase}})
	if !res.OK {
		t.Fatal(res.Reason)
	}
	want := strings.Replace(overlay, "flow stays\n", "flow stays\n    replicaCount: 2\n", 1)
	if res.NewContent != want {
		t.Fatalf("got\n%s\nwant\n%s", res.NewContent, want)
	}
}

func TestBaseAddUnderAnEmptyValuesKeyAndNestedPath(t *testing.T) {
	res := Edit([]RepoFile{{"o.yaml", "kind: HelmRelease\nmetadata:\n  name: headlamp\nspec:\n  values:\n"}}, HelmRef{Name: "headlamp"},
		ChangeSpec{Action: "set_resources", Changes: []sqsgitops.Change{{Field: "limits.memory", From: "512Mi", To: "1Gi"}}},
		[]RepoFile{{"b.yaml", headlampBase}})
	want := "kind: HelmRelease\nmetadata:\n  name: headlamp\nspec:\n  values:\n    resources:\n      limits:\n        memory: 1Gi\n"
	if !res.OK || res.NewContent != want {
		t.Fatalf("%+v", res)
	}
}

func TestBaseAddRefusesAFlowValuesBlock(t *testing.T) {
	res := Edit([]RepoFile{{"o.yaml", "kind: HelmRelease\nmetadata:\n  name: headlamp\nspec:\n  values: {}\n"}}, HelmRef{Name: "headlamp"},
		ChangeSpec{Action: "scale", Changes: []sqsgitops.Change{{Field: "replicas", From: 1.0, To: 2.0}}},
		[]RepoFile{{"b.yaml", headlampBase}})
	if res.OK || !strings.Contains(res.Reason, "can't be added") {
		t.Fatalf("%+v", res)
	}
}

func TestFindKey(t *testing.T) {
	doc := "spec:\n  values:\n    replicaCount: 2\n    image:\n      tag: \"1.4.0\"\n"
	if k, ok := FindKey(doc, "replicaCount", "2"); !ok || k.Line != 3 || k.Key != "spec.values.replicaCount" || k.GitValue != "2" || k.Drift {
		t.Fatalf("%+v %v", k, ok)
	}
	if k, ok := FindKey(doc, "tag", "9.9.9"); !ok || k.Line != 5 || !k.Drift || k.GitValue != "1.4.0" {
		t.Fatalf("drift: %+v %v", k, ok)
	}
	if _, ok := FindKey(doc, "nope", "1"); ok {
		t.Fatal("absent key must not be found")
	}
	if _, ok := FindKey(doc+"  other:\n    tag: x\n", "tag", "x"); !ok {
		t.Fatal("a single value match is found")
	}
	if _, ok := FindKey("a:\n  tag: x\nb:\n  tag: x\n", "tag", "x"); ok {
		t.Fatal("ambiguous matches must not be guessed")
	}
}

func TestLocateOneListingPerPrefixFreshReads(t *testing.T) {
	overlay := RepoFile{"apps/dev/applications/orders-api/release.yaml", "kind: HelmRelease\nmetadata:\n  name: orders-api\nspec:\n  values:\n    replicaCount: 2"}
	tree := newMemTree(overlay, RepoFile{"apps/dev/applications/payments/release.yaml", "kind: HelmRelease\nmetadata:\n  name: payments\nspec:\n  values:\n    replicaCount: 1"})
	two, one := 2, 1
	p, err := Locate(context.Background(), tree, sqsgitops.Request{Op: sqsgitops.OpLocate, PathPrefix: "apps/dev/applications", Targets: []sqsgitops.Target{
		{Name: "orders-api", Namespace: "x", Current: sqsgitops.Current{Replicas: &two}},
		{Name: "payments", Namespace: "x", Current: sqsgitops.Current{Replicas: &one}},
	}})
	if err != nil || p.Revision != "abc1234" || p.Op != "locate" || len(p.Releases) != 2 || p.Releases[1].Keys.Replicas.Line != 6 {
		t.Fatalf("%+v %v", p, err)
	}
	// overlay prefix and its derived base prefix: once each, however many targets
	if len(tree.lists) != 2 || tree.lists[0] == tree.lists[1] {
		t.Fatalf("listings: %v", tree.lists)
	}
	for _, r := range tree.reads {
		if !strings.HasSuffix(r, "@") {
			t.Fatalf("a locate read must be of the configured branch, fresh: %s", r)
		}
	}
}

func TestLocateRefusesTooManyTargets(t *testing.T) {
	targets := make([]sqsgitops.Target, MaxLocateTargets+1)
	if _, err := Locate(context.Background(), newMemTree(), sqsgitops.Request{Targets: targets}); err == nil {
		t.Fatal("51 targets must be refused")
	}
	if _, err := Locate(context.Background(), newMemTree(), sqsgitops.Request{}); err == nil {
		t.Fatal("no targets must be refused")
	}
}

func TestLocateReplicasZeroIsDeclared(t *testing.T) {
	zero := 0
	tree := newMemTree(RepoFile{"apps/dev/a/release.yaml", "kind: HelmRelease\nmetadata:\n  name: z\nspec:\n  values:\n    replicaCount: 0"})
	p, _ := Locate(context.Background(), tree, sqsgitops.Request{PathPrefix: "apps/dev/a", Targets: []sqsgitops.Target{{Name: "z", Namespace: "n", Current: sqsgitops.Current{Replicas: &zero}}}})
	if k := p.Releases[0].Keys.Replicas; k == nil || k.Line != 6 || k.Drift {
		t.Fatalf("%+v", p.Releases[0])
	}
}
