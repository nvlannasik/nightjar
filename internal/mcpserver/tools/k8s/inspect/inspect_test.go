package inspect

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/k8stest"
)

// TestCases runs testdata/cases.json: each .expected.json is what the TypeScript handler printed
// for the same case (see k8stest).
func TestCases(t *testing.T) {
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) // the clock the TypeScript outputs were generated under
	k8stest.Run(t, func(c *k8s.Clients, cfg mcpserver.Config) []mcpserver.Tool {
		return toolsAt(c, cfg, func() time.Time { return fixed })
	})
}

func assertMatch(t *testing.T, s, re string) {
	t.Helper()
	if !regexp.MustCompile(re).MatchString(s) {
		t.Errorf("%q does not match /%s/", s, re)
	}
}

func assertNoMatch(t *testing.T, s, re string) {
	t.Helper()
	if regexp.MustCompile(re).MatchString(s) {
		t.Errorf("%q matches /%s/", s, re)
	}
}

// Live 2026-09-29: `app=checkout-gateway` returned `[]` twice in one investigation; the chart
// labels `app.kubernetes.io/name`. Label sets below are the sample-apps pods' own, trimmed.
func sampleApps() []map[string]string {
	var out []map[string]string
	for _, n := range []string{"checkout-gateway", "orders-api", "storefront"} {
		out = append(out, map[string]string{"app.kubernetes.io/name": n, "app.kubernetes.io/managed-by": "Helm", "pod-template-hash": "774f8b79dd"})
	}
	return out
}

// Bench C06: "check the logs for api" — three Deployments whose `app` values all contain "api".
func c06() []map[string]string {
	var out []map[string]string
	for _, app := range []string{"api-gateway", "payments-api", "api-worker"} {
		for i := range 4 {
			out = append(out, map[string]string{"app": app, "pod-template-hash": fmt.Sprintf("%s-h%d", app, i)})
		}
	}
	return out
}

func TestSelectorMissNamesTheKeyTheValueLivesUnder(t *testing.T) {
	note := selectorMissNote("sample-apps", "app=checkout-gateway", sampleApps())
	assertMatch(t, note, "`app\\.kubernetes\\.io/name=checkout-gateway` \\(1 pod\\(s\\)\\) — use that as label_selector")
}

func TestSelectorMissNothingFoundListsKeysAndEmptyNamespaceSaysSo(t *testing.T) {
	note := selectorMissNote("sample-apps", "app=payments", sampleApps())
	assertMatch(t, note, "no pod there carries that value")
	assertMatch(t, note, `3 pod\(s\) in the namespace; label keys in use: app\.kubernetes\.io/managed-by, app\.kubernetes\.io/name, pod-template-hash`)
	assertMatch(t, selectorMissNote("empty-ns", "app=x", nil), "no pod at all")
}

func TestSelectorMissShortenedNameListsContainingValuesAndSaysAmbiguous(t *testing.T) {
	note := selectorMissNote("bench-c06", "app=api", c06())
	assertMatch(t, note, "matches `app=api` exactly, but 3 label value\\(s\\) contain it")
	assertMatch(t, note, "`app=api-gateway` \\(4 pod\\(s\\)\\), `app=payments-api` \\(4 pod\\(s\\)\\), `app=api-worker` \\(4 pod\\(s\\)\\)")
	assertMatch(t, note, "ambiguous")
	// per-pod keys are never candidates, though every hash above contains "api"
	assertNoMatch(t, note, "pod-template-hash")
	// the selector's key may be wrong too: a name key is still searched
	assertMatch(t, selectorMissNote("sample-apps", "name=checkout", sampleApps()),
		"`app\\.kubernetes\\.io/name=checkout-gateway` \\(1 pod\\(s\\)\\)\\. It is a candidate, not a match")
	// one letter matches everything and says nothing
	assertMatch(t, selectorMissNote("bench-c06", "app=a", c06()), "no pod there carries that value")
}

func TestSelectorMissSetBasedSelectorDoesNotCrash(t *testing.T) {
	assertMatch(t, selectorMissNote("sample-apps", "app in (a,b),tier", sampleApps()), "label keys in use")
}

func ptr[T any](v T) *T { return &v }

func TestRolloutDeploymentMapsReplicaFieldsAndCompleteFlag(t *testing.T) {
	done := rolloutDeployment(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "p"},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr(int32(3)), Strategy: appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType}},
		Status:     appsv1.DeploymentStatus{UpdatedReplicas: 3, ReadyReplicas: 3, AvailableReplicas: 3},
	})
	if done.Desired != 3 || !done.Complete || done.Strategy != "RollingUpdate" {
		t.Errorf("%+v", done)
	}
	stuck := rolloutDeployment(&appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{Replicas: ptr(int32(3))},
		Status: appsv1.DeploymentStatus{UpdatedReplicas: 1, ReadyReplicas: 1, UnavailableReplicas: 2,
			Conditions: []appsv1.DeploymentCondition{{Type: "Progressing", Status: "False", Reason: "ProgressDeadlineExceeded"}}},
	})
	if stuck.Complete || stuck.Unavailable != 2 || stuck.Conditions[0].Reason != "ProgressDeadlineExceeded" {
		t.Errorf("%+v", stuck)
	}
}

func TestRolloutDaemonSetReadsNumberScheduledFieldsNotReplicas(t *testing.T) {
	ds := rolloutDaemonSet(&appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "node-exporter"},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: 5, UpdatedNumberScheduled: 5, NumberReady: 4, NumberAvailable: 4, NumberUnavailable: 1},
	})
	if ds.Desired != 5 || ds.Ready != 4 || ds.Unavailable != 1 || ds.Complete { // 1 unavailable
		t.Errorf("%+v", ds)
	}
}

func TestSubjectMatchesSAMatchesAServiceAccountSubject(t *testing.T) {
	sa := func(name, ns string) rbacv1.Subject {
		return rbacv1.Subject{Kind: "ServiceAccount", Name: name, Namespace: ns}
	}
	rows := []struct {
		subjects []rbacv1.Subject
		want     bool
	}{
		{[]rbacv1.Subject{sa("mcp", "devops-tools")}, true},
		{[]rbacv1.Subject{sa("mcp", "")}, true}, // ns omitted -> binding ns
		{[]rbacv1.Subject{sa("other", "devops-tools")}, false},
		{[]rbacv1.Subject{{Kind: "User", Name: "mcp"}}, false}, // not a SA
		{nil, false},
	}
	for _, r := range rows {
		if got := subjectMatchesSA(r.subjects, "mcp", "devops-tools"); got != r.want {
			t.Errorf("%v: got %v", r.subjects, got)
		}
	}
}

func TestInvalidArgumentsAreRefusedBeforeAnyRead(t *testing.T) {
	rows := []struct{ tool, args, want string }{
		{"k8s_list_events", `{"since_minutes":0}`, "since_minutes: Too small: expected number to be >0"},
		{"k8s_list_events", `{"since_minutes":1.5}`, "since_minutes: Invalid input: expected int, received number"},
		{"k8s_get_rollout_status", `{"name":""}`, "name: Too small: expected string to have >=1 characters"},
		{"k8s_get_sa_permissions", `{"serviceaccount":""}`, "serviceaccount: Too small: expected string to have >=1 characters"},
	}
	for _, r := range rows {
		got := k8stest.CallRaw(t, Tools, r.tool, r.args)
		if !strings.HasSuffix(got, r.want) {
			t.Errorf("%s %s: got %q", r.tool, r.args, got)
		}
	}
}
