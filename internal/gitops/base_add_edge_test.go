package gitops

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

func addReplicas(overlay string) EditResult {
	return Edit([]RepoFile{{"o.yaml", overlay}}, HelmRef{Name: "headlamp"},
		ChangeSpec{Action: "scale", Changes: []sqsgitops.Change{{Field: "replicas", From: 1.0, To: 3.0}}},
		[]RepoFile{{"b.yaml", headlampBase}})
}

func TestBaseAddEditsTheHelmReleaseDocument(t *testing.T) {
	cm := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: headlamp\ndata:\n  a: b\n"
	hr := "kind: HelmRelease\nmetadata:\n  name: headlamp\nspec:\n  values:\n    image:\n      tag: v1\n"
	res := addReplicas(cm + "---\n" + hr)
	want := cm + "---\n" + strings.Replace(hr, "tag: v1\n", "tag: v1\n    replicaCount: 3\n", 1)
	if !res.OK || res.NewContent != want {
		t.Fatalf("%+v", res)
	}
	// the HelmRelease first, a ConfigMap after: the insert must not run into the next document
	res = addReplicas(hr + "---\n" + cm)
	if !res.OK || res.NewContent != strings.Replace(hr, "tag: v1\n", "tag: v1\n    replicaCount: 3\n", 1)+"---\n"+cm {
		t.Fatalf("%+v", res)
	}
	two := addReplicas(hr + "---\n" + hr)
	if two.OK || !strings.Contains(two.Reason, "2 documents") {
		t.Fatalf("two HelmReleases of the name must refuse: %+v", two)
	}
}

func TestBaseAddKeepsMultiLineValuesIntact(t *testing.T) {
	head := "kind: HelmRelease\nmetadata:\n  name: headlamp\nspec:\n  values:\n    image:\n      tag: v1\n"
	for name, last := range map[string]string{
		"double quoted": "    foo: \"multi\n      line\"\n",
		"single quoted": "    foo: 'multi\n      line'\n",
		"plain":         "    foo: multi\n      line\n",
		"flow sequence": "    foo: [a,\n      b]\n",
		"flow mapping":  "    foo: {a: 1,\n      b: 2}\n",
		"literal":       "    foo: |\n      one\n\n      two\n",
	} {
		t.Run(name, func(t *testing.T) {
			src := head + last + "\n# trailing comment\n"
			res := addReplicas(src)
			if !res.OK {
				t.Fatal(res.Reason)
			}
			var before, after map[string]any
			if yaml.Unmarshal([]byte(src), &before) != nil || yaml.Unmarshal([]byte(res.NewContent), &after) != nil {
				t.Fatalf("unparseable:\n%s", res.NewContent)
			}
			bv := before["spec"].(map[string]any)["values"].(map[string]any)
			av := after["spec"].(map[string]any)["values"].(map[string]any)
			if av["replicaCount"] != 3 {
				t.Fatalf("new key missing:\n%s", res.NewContent)
			}
			delete(av, "replicaCount")
			if !equalYAML(bv, av) {
				t.Fatalf("an existing value changed:\n%s", res.NewContent)
			}
			if !strings.HasPrefix(res.NewContent, src[:len(head)+len(last)]) {
				t.Fatalf("the insert must follow the last value:\n%s", res.NewContent)
			}
		})
	}
}

func equalYAML(a, b any) bool {
	x, _ := yaml.Marshal(a)
	y, _ := yaml.Marshal(b)
	return string(x) == string(y)
}

func TestBaseAddFollowsCRLFAndIndentStep(t *testing.T) {
	src := "kind: HelmRelease\r\nmetadata:\r\n    name: headlamp\r\nspec:\r\n    values:\r\n        image:\r\n            tag: v1\r\n"
	res := Edit([]RepoFile{{"o.yaml", src}}, HelmRef{Name: "headlamp"},
		ChangeSpec{Action: "set_resources", Changes: []sqsgitops.Change{{Field: "limits.memory", From: "512Mi", To: "1Gi"}}},
		[]RepoFile{{"b.yaml", headlampBase}})
	want := src + "        resources:\r\n            limits:\r\n                memory: 1Gi\r\n"
	if !res.OK || res.NewContent != want {
		t.Fatalf("%+v", res)
	}
}

func TestBaseAddKeepsHashLinesInsideBlockScalars(t *testing.T) {
	head := "kind: HelmRelease\nmetadata:\n  name: headlamp\nspec:\n  values:\n    image:\n      tag: v1\n"
	for name, last := range map[string]string{
		"literal": "    foo: |\n      one\n      # not a comment\n",
		"folded":  "    foo: >\n      one\n      # not a comment\n",
	} {
		t.Run(name, func(t *testing.T) {
			res := addReplicas(head + last)
			if !res.OK || res.NewContent != head+last+"    replicaCount: 3\n" {
				t.Fatalf("%+v", res)
			}
		})
	}
}

func TestBaseAddLeavesTrailingCommentToTheNextDocument(t *testing.T) {
	hr := "kind: HelmRelease\nmetadata:\n  name: headlamp\nspec:\n  values:\n    image:\n      tag: v1\n"
	res := addReplicas(hr + "# keep\n---\nkind: ConfigMap\n")
	if !res.OK || res.NewContent != hr+"    replicaCount: 3\n# keep\n---\nkind: ConfigMap\n" {
		t.Fatalf("%+v", res)
	}
	// a marker needs a separator after it: `---x` is a value, not a document start
	res = addReplicas(hr + "    note: x\n---x\n")
	if res.OK && strings.Contains(res.NewContent, "---x\n    replicaCount") {
		t.Fatalf("%+v", res)
	}
}

func TestBaseAddCRLFWithoutTrailingNewline(t *testing.T) {
	src := "kind: HelmRelease\r\nmetadata:\r\n  name: headlamp\r\nspec:\r\n  values:\r\n    image:\r\n      tag: v1"
	res := addReplicas(src)
	if !res.OK || res.NewContent != src+"\r\n    replicaCount: 3" {
		t.Fatalf("%q", res.NewContent)
	}
}
