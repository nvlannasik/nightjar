package gates

import (
	"encoding/json"
	"strings"
	"testing"
)

func listing(t *testing.T, items ...map[string]any) string {
	t.Helper()
	b, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Bench B04, 2026-10-07 and -08: `payments` is a StatefulSet, the re-asked proposal said
// `kind: deployment`, and every kind-keyed check behind it failed open.
func TestWrongKindNamesTheKindItIs(t *testing.T) {
	sts := listing(t, map[string]any{"name": "payments", "containers": []any{map[string]any{"name": "api", "image": "busybox:1.36"}}})
	none := "[]"
	why := WrongKindRefusal("k8s_set_image", map[string]any{"namespace": "bench-b04", "name": "payments", "kind": "deployment"},
		map[string]string{"deployment": none, "statefulset": sts, "daemonset": none})
	for _, w := range []string{"`bench-b04/payments` is a StatefulSet, not a Deployment", "kind: statefulset"} {
		if !strings.Contains(why, w) {
			t.Fatalf("%q missing from %q", w, why)
		}
	}
	// no kind at all means deployment to the MCP server, so it is the same mistake
	if WrongKindRefusal("k8s_rollout_restart", map[string]any{"namespace": "bench-b04", "name": "payments"},
		map[string]string{"deployment": none, "statefulset": sts}) == "" {
		t.Fatal("a missing kind is a deployment")
	}
}

func TestKindGateLetsThroughWhatItCannotJudge(t *testing.T) {
	sts := listing(t, map[string]any{"name": "payments"})
	p := map[string]any{"namespace": "x", "name": "payments", "kind": "statefulset"}
	with := func(kind string) map[string]any {
		return map[string]any{"namespace": "x", "name": "payments", "kind": kind}
	}
	for name, c := range map[string]struct {
		action   string
		params   map[string]any
		listings map[string]string
	}{
		"right kind":          {"k8s_set_image", p, map[string]string{"statefulset": sts}},
		"own kind unreadable": {"k8s_set_image", with("deployment"), map[string]string{"deployment": "Error: timeout", "statefulset": sts}},
		"both hold the name":  {"k8s_set_image", with("deployment"), map[string]string{"deployment": sts, "statefulset": sts}},
		"not a workload":      {"k8s_delete_pod", map[string]any{"namespace": "x", "pod": "payments-0"}, map[string]string{"deployment": "[]", "statefulset": sts}},
		"another list is not read": {"k8s_rollout_restart", map[string]any{"namespace": "monitoring", "name": "prometheus-server", "kind": "deployment"},
			map[string]string{"deployment": listing(t, map[string]any{"name": "monitoring-prometheus-server"}), "statefulset": "Error: forbidden", "daemonset": "[]"}},
	} {
		if got := WrongKindRefusal(c.action, c.params, c.listings); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Nowhere, every listing read: refused since 2026-11-14 (bench C12), with the close names.
func TestNoKindHoldsTheNameNamesTheClose(t *testing.T) {
	deps := listing(t, map[string]any{"name": "monitoring-prometheus-server"}, map[string]any{"name": "grafana"})
	why := WrongKindRefusal("k8s_rollout_restart", map[string]any{"namespace": "monitoring", "name": "prometheus-server", "kind": "deployment"},
		map[string]string{"deployment": deps, "statefulset": "[]", "daemonset": "[]"})
	for _, w := range []string{"no Deployment, StatefulSet or DaemonSet named `prometheus-server`", "Deployment `monitoring-prometheus-server`"} {
		if !strings.Contains(why, w) {
			t.Fatalf("%q missing from %q", w, why)
		}
	}
}

func TestEveryKindHasAListingTool(t *testing.T) {
	for _, k := range Kinds {
		if ListingForKind[k] == "" {
			t.Fatal(k)
		}
	}
	if len(WorkloadActions) != 4 {
		t.Fatal(WorkloadActions)
	}
}
