package gates

import (
	"reflect"
	"strings"
	"testing"
)

func pd(name string, ready bool, restarts float64, status string) PodState {
	return PodState{Name: name, Ready: ready, Restarts: restarts, Status: status}
}

func run(name string, ready bool) PodState { return pd(name, ready, 0, "Running") }

func delPod(target string, pods ...PodState) string {
	return ReplacementRefusal("k8s_delete_pod", map[string]any{"namespace": "x", "pod": target}, pods)
}

func restartOf(name string, pods ...PodState) string {
	return ReplacementRefusal("k8s_rollout_restart", map[string]any{"namespace": "x", "name": name}, pods)
}

func mustContain(t *testing.T, got string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(got, s) {
			t.Errorf("%q does not contain %q", got, s)
		}
	}
}

func TestDeleteOnSingleReplicaIsRefused(t *testing.T) {
	r := delPod("settlement-worker-55f4d46d77-rdtm9", pd("settlement-worker-55f4d46d77-rdtm9", false, 4, "Running"))
	mustContain(t, r, "single replica", "puts it in the spec")
}

func TestRestartRefusedOnceKubeletRestartedEveryPod(t *testing.T) {
	mustContain(t, restartOf("storefront", pd("storefront-6796dcf65d-jq2qh", false, 3, "Running")), "already done that 3 time(s)")
}

func TestWedgedPodAmongHealthySiblingsKeepsItsCard(t *testing.T) {
	if r := delPod("api-6b747db7c9-zwdcv", run("api-6b747db7c9-zwdcv", false), run("api-6b747db7c9-m4p8t", true), run("api-6b747db7c9-q1x7v", true)); r != "" {
		t.Fatal(r)
	}
}

func TestSiblingsAreSameReplicaSet(t *testing.T) {
	r := delPod("web-frontend-fc9b67d8f-bzbf9", run("web-frontend-fc9b67d8f-bzbf9", false), run("web-frontend-f5497dbc7-aaaaa", true), run("web-frontend-f5497dbc7-bbbbb", true))
	mustContain(t, r, "no healthy sibling")
}

func TestRestartRefusedWhenNoPodReachedRunning(t *testing.T) {
	r := restartOf("checkout-gateway", pd("checkout-gateway-7d9f-x2k", false, 0, "Pending"))
	mustContain(t, r, "has reached Running", "failed before its process did")
	mustContain(t, restartOf("web-frontend", pd("web-frontend-fc9b67d8f-bzbf9", false, 0, "Pending"), run("web-frontend-f5497dbc7-aaaaa", true)), "in flight and stuck")
	if r := restartOf("api", pd("api-1-a", false, 0, "")); r != "" {
		t.Fatal("an unknown phase is not evidence", r)
	}
}

func TestRestartWithAnyPodReadyIsLeftAlone(t *testing.T) {
	if r := restartOf("api", pd("api-1-a", false, 2, "Running"), run("api-1-b", true)); r != "" {
		t.Fatal(r)
	}
	mustContain(t, restartOf("storefront", run("storefront-1-a", false)), "zero restarts")
}

func TestReplacementRefusesNothingItCannotRead(t *testing.T) {
	if delPod("api-1-a") != "" || restartOf("api") != "" {
		t.Fatal("no pods")
	}
	if ReplacementRefusal("k8s_set_image", map[string]any{"namespace": "x", "name": "api"}, []PodState{pd("api-1-a", false, 9, "Running")}) != "" {
		t.Fatal("other action")
	}
	if delPod("api", pd("api", false, 3, "Running")) != "" {
		t.Fatal("no dash, no sibling prefix")
	}
	for _, raw := range []string{"not json", `{"a":1}`, "[{}]"} {
		if got := ParsePods(raw); len(got) != 0 {
			t.Fatal(raw, got)
		}
	}
}

func TestParsePodsDefaultsTheFieldsItNeeds(t *testing.T) {
	raw := `Here are the pods:
[{"name":"api-1-a","namespace":"x","status":"Running","ready":false,"restarts":7,"node":"w1"},{"name":"api-1-b","status":"Running","ready":true}]`
	want := []PodState{pd("api-1-a", false, 7, "Running"), pd("api-1-b", true, 0, "Running")}
	if got := ParsePods(raw); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestReplacementActionsAreTheTwoRebuilders(t *testing.T) {
	if !reflect.DeepEqual(ReplacementActions, []string{"k8s_delete_pod", "k8s_rollout_restart"}) {
		t.Fatal(ReplacementActions)
	}
}

func TestStuckRolloutWithOldReplicaSetServing(t *testing.T) {
	pods := ParsePods(`[{"name":"web-frontend-7c9d4b6f8-aaaaa","ready":true,"restarts":0,"status":"Running"},{"name":"web-frontend-fc9b67d8f-bbbbb","ready":false,"restarts":0,"status":"Running"}]`)
	mustContain(t, ReplacementRefusal("k8s_rollout_restart", map[string]any{"name": "web-frontend"}, pods),
		"rollout of `web-frontend` is in flight and stuck", "web-frontend-fc9b67d8f", "web-frontend-7c9d4b6f8")
}

func TestOneReplicaSetAndStatefulSetAndPrefixOvermatchNeverReadAsRollout(t *testing.T) {
	cases := map[string][]PodState{
		"web-frontend": {run("web-frontend-7c9d4b6f8-aaaaa", true), run("web-frontend-7c9d4b6f8-bbbbb", false)},
		"payments":     {run("payments-api-7d9f4c2b1-aaaaa", true), run("payments-6b747db7c9-bbbbb", false)},
		"db":           {run("db-0", true), run("db-1", false)},
	}
	for name, pods := range cases {
		if r := restartOf(name, pods...); r != "" {
			t.Errorf("%s: %s", name, r)
		}
	}
}

func TestRunningNeverReadyNeverRestarted(t *testing.T) {
	mustContain(t, restartOf("storefront", run("storefront-6796dcf65d-9qhq4", false)),
		"Running with zero restarts and not one is ready", "readiness check", "WAS serving and stopped")
	mustContain(t, restartOf("storefront", pd("storefront-6796dcf65d-9qhq4", false, 3, "Running"), pd("storefront-6796dcf65d-aaaaa", false, 2, "Running")), "kubelet has already done")
	if r := restartOf("storefront", run("storefront-6796dcf65d-9qhq4", false), run("storefront-6796dcf65d-aaaaa", true)); r != "" {
		t.Fatal(r)
	}
}

func TestFlappingPodDoesNotCountAsServing(t *testing.T) {
	mustContain(t, restartOf("settlement-worker", pd("settlement-worker-55f4d46d77-7c4zh", true, 2, "Running")), "kubelet has already done")
	if r := restartOf("api", run("api-1-a", true), pd("api-1-b", false, 1, "Running")); r != "" {
		t.Fatal(r)
	}
	r := ReplacementRefusal("k8s_delete_pod", map[string]any{"pod": "api-6b747db7c9-zwdcv"},
		[]PodState{pd("api-6b747db7c9-zwdcv", false, 3, "Running"), pd("api-6b747db7c9-m4p8t", true, 4, "Running")})
	if !strings.Contains(r, "no healthy sibling") && !strings.Contains(r, "all 2 pods are unready") {
		t.Fatal(r)
	}
}

func TestRestartedPodThatReadsReadyIsNotCalledUnready(t *testing.T) {
	r := restartOf("checkout-gateway", pd("checkout-gateway-774f8b79dd-lwhs4", true, 3, "Running"))
	mustContain(t, r, "already done that 3 time(s)", "1 of 1 pod(s) of `checkout-gateway` read as ready")
	if strings.Contains(r, "unready") {
		t.Fatal(r)
	}
}

var agentPods = []PodState{run("devops-ai-agent-5d75db8498-phzcr", true), run("devops-ai-agent-5d75db8498-k2x9q", true)}

const certRCA = "Certificate `workload-cert` in `devops-tools` expires in 18 days; renewal is due at renewalTime."

func TestHealthyRestartNothingNamesIsRefused(t *testing.T) {
	r := HealthyTargetRefusal("k8s_rollout_restart", map[string]any{"namespace": "devops-tools", "name": "devops-ai-agent"}, agentPods, certRCA)
	mustContain(t, r, "all 2 pod(s) of `devops-ai-agent` are ready with zero restarts")
	named := "`devops-ai-agent` pods started before the renewal and still serve the old key pair."
	if HealthyTargetRefusal("k8s_rollout_restart", map[string]any{"name": "devops-ai-agent"}, agentPods, named) != "" {
		t.Fatal("named")
	}
}

func TestNameInsideLongerNameIsNotAMention(t *testing.T) {
	pods := []PodState{run("api-6b747db7c9-zwdcv", true)}
	if HealthyTargetRefusal("k8s_rollout_restart", map[string]any{"name": "api"}, pods, "`payments-api` returns 500s") == "" {
		t.Fatal("payments-api is a different workload")
	}
}

func TestServiceOfTheSameNameIsNotAMentionOfTheWorkload(t *testing.T) {
	pods := []PodState{run("api-7bc9f54598-cl54l", true), run("api-7bc9f54598-f8swn", true)}
	params := map[string]any{"namespace": "bench-a10", "name": "api"}
	for _, rca := range []string{
		"1. *Symptom:* Service `bench-a10/api` has no ready endpoints — _k8s_get_endpoints_ `bench-a10/api`",
		"The Service api selects no pods: its selector is app=api-v2",
		"`bench-a10/Service/api` has readyCount 0",
		"svc/api has no endpoints; ingress `api` routes to it\nalertname=KubernetesServiceHasNoReadyEndpoints service=api",
	} {
		mustContain(t, HealthyTargetRefusal("k8s_rollout_restart", params, pods, rca), "all 2 pod(s) of `api`")
	}
	for _, rca := range []string{"Service `api` is fine; Deployment `api` holds a wedged connection pool", "`api` pods stopped answering after the cert renewal"} {
		if HealthyTargetRefusal("k8s_rollout_restart", params, pods, rca) != "" {
			t.Fatal(rca)
		}
	}
}

func TestHealthyRuleNeverFiresOnUnreadyOrRestarted(t *testing.T) {
	params := map[string]any{"namespace": "x", "name": "web"}
	for _, pods := range [][]PodState{{run("web-6b747db7c9-a1b2c", false)}, {pd("web-6b747db7c9-a1b2c", true, 1, "Running")}, {run("other-6b747db7c9-a1b2c", true)}} {
		if r := HealthyTargetRefusal("k8s_rollout_restart", params, pods, ""); r != "" {
			t.Fatal(r)
		}
	}
}

func TestHealthyPodDeleteUnlessPodOrWorkloadNamed(t *testing.T) {
	p := "devops-ai-agent-5d75db8498-phzcr"
	params := map[string]any{"namespace": "devops-tools", "pod": p}
	if HealthyTargetRefusal("k8s_delete_pod", params, agentPods, certRCA) == "" {
		t.Fatal("not refused")
	}
	for _, m := range []string{"pod `" + p + "` is wedged", "deployment `devops-ai-agent` is wedged"} {
		if HealthyTargetRefusal("k8s_delete_pod", params, agentPods, m) != "" {
			t.Fatal(m)
		}
	}
}

const a13Log = `pods is forbidden: User \"system:serviceaccount:bench-a13:reporter\" cannot list resource \"pods\" in API group \"\" in the namespace \"bench-a13\"`

func TestRBACDenialRefusesRestartAndDelete(t *testing.T) {
	mustContain(t, RBACRestartRefusal("k8s_rollout_restart", map[string]any{"namespace": "bench-a13", "name": "reporter"}, a13Log), "RBAC", "`bench-a13/reporter` cannot list `pods`")
	if RBACRestartRefusal("k8s_delete_pod", map[string]any{"namespace": "bench-a13", "pod": "reporter-77d98c47f7-mrcx9"}, a13Log) == "" {
		t.Fatal("delete")
	}
	ours := `User "system:serviceaccount:devops-tools:devops-mcp-server" cannot list resource "secrets"`
	if RBACRestartRefusal("k8s_rollout_restart", map[string]any{"namespace": "bench-a13", "name": "reporter"}, ours) != "" ||
		RBACRestartRefusal("k8s_set_image", map[string]any{"namespace": "bench-a13"}, a13Log) != "" ||
		RBACRestartRefusal("k8s_rollout_restart", map[string]any{"namespace": "bench-a13"}, "") != "" {
		t.Fatal("must refuse nothing")
	}
}

func TestRBACDenialReadsThroughAnyEscapeDepth(t *testing.T) {
	bs := strings.Repeat(`\`, 7)
	loki := `"pods is forbidden: User ` + bs + `"system:serviceaccount:bench-a13:reporter` + bs + `" cannot list resource ` + bs + `"pods` + bs + `" in API group`
	if RBACRestartRefusal("k8s_rollout_restart", map[string]any{"namespace": "bench-a13", "name": "reporter"}, loki) == "" {
		t.Fatal("loki")
	}
}

var c01Pods = []PodState{run("web-55f66d8cdf-6vbfv", true), run("web-55f66d8cdf-x2k9p", true)}

const (
	c01Root   = "1. *Symptom:* Pods in `bench-c01/web` are generating readiness probe failure events — _k8s_list_events_ `bench-c01`\n2. *Because:* The readiness probe is attempting to connect to `http://<pod-ip>:80/` but receives \"connection refused\" — _k8s_list_events_ `bench-c01`\n3. *Because:* Despite the error, NGINX is running and successfully serving `GET /` requests as confirmed by access logs"
	c01Reason = "Readiness probe misconfiguration causing repeated failures despite functional NGINX; restarting ensures consistent state after probe fix"
)

func TestRestartArguedFromFailingProbeRefusedWhenPodsPass(t *testing.T) {
	params := map[string]any{"namespace": "bench-c01", "name": "web"}
	if HealthyTargetRefusal("k8s_rollout_restart", params, c01Pods, c01Root) != "" {
		t.Fatal("the door it came through")
	}
	for _, claim := range []string{c01Root, c01Reason, "health check gagal terus di `web`", "the misconfigured liveness probe on `web`"} {
		mustContain(t, PassingProbeRefusal("k8s_rollout_restart", params, c01Pods, claim), "all 2 pod(s) of `web` are Ready with zero restarts")
	}
}

func TestPodDeleteArguedFromFailingProbe(t *testing.T) {
	params := map[string]any{"namespace": "bench-c01", "pod": "web-55f66d8cdf-6vbfv"}
	reason := "Readiness probe failing due to connection refused on port 80, while other pod in the same deployment is healthy, indicating a node-level issue affecting only this pod"
	mustContain(t, PassingProbeRefusal("k8s_delete_pod", params, c01Pods, reason), "pod delete is argued", "pod `web-55f66d8cdf-6vbfv` is Ready with zero restarts", "a pod delete rebuilds unchanged")
	for _, pods := range [][]PodState{{run("web-55f66d8cdf-6vbfv", false), c01Pods[1]}, {pd("web-55f66d8cdf-6vbfv", true, 3, "Running")}} {
		if PassingProbeRefusal("k8s_delete_pod", params, pods, reason) != "" {
			t.Fatal(pods)
		}
	}
	if PassingProbeRefusal("k8s_delete_pod", map[string]any{"pod": "web-55f66d8cdf-gone1"}, c01Pods, reason) != "" {
		t.Fatal("gone")
	}
	if PassingProbeRefusal("k8s_delete_pod", params, []PodState{c01Pods[0], run("web-55f66d8cdf-x2k9p", false)}, reason) == "" {
		t.Fatal("only its own pod counts")
	}
}

func TestProbeRuleLeavesAloneWhatPodListDoesNotContradict(t *testing.T) {
	params := map[string]any{"namespace": "bench-c01", "name": "web"}
	for _, claim := range []string{"`web` still serves the certificate from before the renewal", "The probe passes. The upstream call failed with a stale token."} {
		if PassingProbeRefusal("k8s_rollout_restart", params, c01Pods, claim) != "" {
			t.Fatal(claim)
		}
	}
	for _, pods := range [][]PodState{{run("web-55f66d8cdf-6vbfv", false)}, {pd("web-55f66d8cdf-6vbfv", true, 2, "Running")}, {run("other-6b747db7c9-a1b2c", true)}} {
		if PassingProbeRefusal("k8s_rollout_restart", params, pods, c01Reason) != "" {
			t.Fatal(pods)
		}
	}
	if PassingProbeRefusal("k8s_set_image", params, c01Pods, c01Reason) != "" {
		t.Fatal("other action")
	}
}

// A claim with an emoji counts two UTF-16 units per character in JS, so the {0,80} window is shorter.
func TestProbeWindowCountsUTF16Units(t *testing.T) {
	params := map[string]any{"name": "web"}
	in := "probe " + strings.Repeat("😀", 39) + " failed"
	out := "probe " + strings.Repeat("😀", 40) + " failed"
	if PassingProbeRefusal("k8s_rollout_restart", params, c01Pods, in) == "" || PassingProbeRefusal("k8s_rollout_restart", params, c01Pods, out) != "" {
		t.Fatal("window")
	}
}
