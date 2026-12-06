package inspect

import (
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nvlannasik/nightjar/internal/contracts/tools"
)

func item(ns string, labels map[string]string, owner ...string) metav1.ObjectMeta {
	m := metav1.ObjectMeta{Name: "x", Namespace: ns, Labels: labels, CreationTimestamp: metav1.NewTime(time.Date(2026, 9, 26, 19, 4, 40, 0, time.UTC))}
	if len(owner) == 2 {
		yes := true
		m.OwnerReferences = []metav1.OwnerReference{{Kind: owner[0], Name: owner[1], Controller: &yes}}
	}
	return m
}

func none(kind string) kindResult { return kindResult{kind: kind} }

func kindsOf(r nameAnswer) []string {
	var out []string
	for _, m := range r.Matches {
		out = append(out, m.Kind)
	}
	return out
}

// The C10 miss, the right way round: the name belongs to a Service, and asking only about
// Deployments would have come back empty.
func TestANameCarriedByOneKindIsReportedAsThatKind(t *testing.T) {
	r := summarizeByName("bench-c10-cache", "bench-c10", []kindResult{none("Deployment"), {kind: "Service", items: []metav1.ObjectMeta{item("bench-c10", nil)}}}, false)
	if !reflect.DeepEqual(kindsOf(r), []string{"Service"}) || r.Matches[0].ManagedBy != "none" || !strings.Contains(r.Note, "is a Service") {
		t.Errorf("%+v", r)
	}
}

// Verbatim shape of `loki` in monitoring, checked live on 2026-09-28: four kinds, one name.
func TestANameSharedByServeralKindsAsksWhichOneIsMeant(t *testing.T) {
	r := summarizeByName("loki", "monitoring", []kindResult{
		{kind: "StatefulSet", items: []metav1.ObjectMeta{item("monitoring", nil)}},
		{kind: "Service", items: []metav1.ObjectMeta{item("monitoring", nil)}},
		{kind: "ConfigMap", items: []metav1.ObjectMeta{item("monitoring", nil)}},
	}, false)
	if !strings.Contains(r.Note, "more than one kind (StatefulSet, Service, ConfigMap)") {
		t.Errorf("%q", r.Note)
	}
}

func TestNoMatchIsEvidenceOfAbsenceForTheKindsSearchedAndSaysSo(t *testing.T) {
	r := summarizeByName("nope", "", []kindResult{none("Deployment"), none("Service")}, false)
	if len(r.Matches) != 0 || !reflect.DeepEqual(r.Searched, []string{"Deployment", "Service"}) ||
		!strings.Contains(r.Note, "Nothing named `nope` exists in any namespace") || !strings.Contains(r.Note, "k8s_get_custom_resources") {
		t.Errorf("%+v", r)
	}
}

// The load-bearing one: a kind RBAC would not let us read must never turn into "not found".
func TestAKindThatCouldNotBeReadIsReportedNotSilentlyCountedAsAbsent(t *testing.T) {
	r := summarizeByName("db-creds", "prod", []kindResult{none("Deployment"), {kind: "Secret", failed: true}}, false)
	if !reflect.DeepEqual(r.Unreadable, []string{"Secret"}) || !reflect.DeepEqual(r.Searched, []string{"Deployment"}) ||
		!strings.Contains(r.Note, "Could NOT read: Secret — absence there is unknown") {
		t.Errorf("%+v", r)
	}
}

func TestProvenanceAndOwnershipRideAlong(t *testing.T) {
	r := summarizeByName("api-7f9c", "shop", []kindResult{
		{kind: "Pod", items: []metav1.ObjectMeta{item("shop", nil, "ReplicaSet", "api-7f9c5d")}},
		{kind: "ConfigMap", items: []metav1.ObjectMeta{item("shop", map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps"})}},
	}, false)
	if r.Matches[0].OwnedBy != "ReplicaSet/api-7f9c5d" || r.Matches[1].ManagedBy != "flux" || r.Matches[1].CreatedAt != "2026-09-26T19:04:40.000Z" {
		t.Errorf("%+v", r.Matches)
	}
}

// Bench C05, 2026-09-28: the NAMESPACE name was looked up as an object, the answer said nothing
// carried it, and the model invented object names to fill the gap.
func TestANameThatIsANamespaceIsSaidToBeOne(t *testing.T) {
	r := summarizeByName("bench-c05", "", []kindResult{none("Deployment"), none("Service")}, true)
	if !r.IsNamespace || !strings.Contains(r.Note, "is a NAMESPACE") || strings.Contains(r.Note, "Nothing named") {
		t.Errorf("%+v", r)
	}
}

func TestAMatchCarriesThePointerToTheUnusedScan(t *testing.T) {
	r := summarizeByName("bench-c10-cache", "bench-c10", []kindResult{{kind: "Service", items: []metav1.ObjectMeta{item("bench-c10", nil)}}}, false)
	if !strings.Contains(r.Note, "k8s_find_unused_resources") || !strings.Contains(r.Note, "orphanKeys") {
		t.Errorf("%q", r.Note)
	}
}

// The agent's injection detector exempts this sentence by its exact words, so a match must END
// with it (before any unreadable note), and no match must not carry it at all.
func TestFindByNameEndsWithServerHint(t *testing.T) {
	hit := summarizeByName("web", "ns", []kindResult{{kind: "Service", items: []metav1.ObjectMeta{item("ns", nil)}}}, false)
	if !strings.HasSuffix(hit.Note, tools.FindByNameHint) {
		t.Errorf("note does not end with the hint: %q", hit.Note)
	}
	miss := summarizeByName("web", "ns", []kindResult{none("Service")}, false)
	if strings.Contains(miss.Note, "k8s_find_unused_resources") || strings.Contains(miss.Note, tools.FindByNameHint) {
		t.Errorf("a miss carries the hint: %q", miss.Note)
	}
}
