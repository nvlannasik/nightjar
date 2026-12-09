package guards

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func eq(t *testing.T, got, want []string, msg ...any) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !slices.Equal(got, want) {
		t.Errorf("%v: got %q want %q", msg, got, want)
	}
}

func sorted(s []string) []string { s = slices.Clone(s); sort.Strings(s); return s }

func toolResult(content string) wire.Message {
	return wire.Message{Role: "user", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "tool_result", ToolUseID: "t1", Content: content}}}}
}

func assistant(text string) wire.Message {
	return wire.Message{Role: "assistant", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "text", Text: text}}}}
}

func toolCall(name string, input map[string]any) wire.Message {
	return wire.Message{Role: "assistant", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "tool_use", ID: "t1", Name: name, Input: input}}}}
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

var (
	services = toolResult(js([]map[string]any{{"namespace": "default", "name": "order-services-svc", "endpoints": []any{}}}))
	pods     = toolResult(js([]map[string]any{
		{"namespace": "sample-apps", "name": "checkout-gateway-6b747db7c9-zwdcv", "ready": false},
		{"namespace": "sample-apps", "name": "storefront-58c9f4d7b8-q2lkn", "ready": true},
	}))
)

func gaps(answer string, trigger string, history ...wire.Message) []string {
	return GroundingGaps(answer, history, trigger)
}

func TestInventedWorkloadDerivedFromARealServiceNameIsAGap(t *testing.T) {
	rca := "*📍 Root Cause*\nRestart `default/order-service` — its endpoints are empty."
	eq(t, gaps(rca, "", services, pods), []string{"order-service"})
}

func TestAPlainPrefixOfARealNameIsNotGrounded(t *testing.T) {
	eq(t, gaps("`order-service`", "", services), []string{"order-service"})
	eq(t, gaps("`order-services-svc`", "", services), nil)
}

func TestAWorkloadNamedOnlyThroughItsPodsIsGrounded(t *testing.T) {
	eq(t, gaps("`sample-apps/checkout-gateway` is failing", "", pods), nil)
}

func TestNamespaceQualifiedNamesAreCheckedInParts(t *testing.T) {
	eq(t, sorted(CitedNames("`sample-apps/orders-api`")), []string{"orders-api", "sample-apps"})
	eq(t, gaps("`sample-apps/orders-api`", "", pods), []string{"orders-api"})
}

func TestQueriesMetricsSelectorsQuantitiesAreNotNames(t *testing.T) {
	noise := "`sum(rate(http_requests_total[5m]))` `http_request_duration_seconds_bucket` `app=nginx` " +
		"`512Mi` `98%` `2026-06-07T14:32:05Z` `CrashLoopBackOff` `504` `p99=450ms` `kubectl get pods`"
	eq(t, CitedNames(noise), nil)
}

func TestBareWordsAreNotChecked(t *testing.T) { eq(t, CitedNames("`storefront` `pending` `x`"), nil) }

func TestANameTheAgentQueriedIsGroundedEvenWhenNoResultRepeatsIt(t *testing.T) {
	h := []wire.Message{
		toolCall("k8s_list_events", map[string]any{"namespace": "sample-apps", "since_minutes": 60}),
		toolResult(js([]map[string]any{{"reason": "Unhealthy", "message": "Readiness probe failed"}})),
	}
	eq(t, GroundingGaps("probes failing in `sample-apps`", h, ""), nil)
}

func TestANameNeverQueriedAndNeverReturnedIsStillAGap(t *testing.T) {
	h := []wire.Message{toolCall("k8s_get_endpoints", map[string]any{"namespace": "default", "service": "order-services-svc"}), services}
	eq(t, GroundingGaps("restart `default/order-service`", h, ""), []string{"order-service"})
}

func TestAssistantTextIsNotEvidence(t *testing.T) {
	h := []wire.Message{assistant("the deployment `default/order-service` is wedged"), services}
	if got := ObservedText(h, ""); strings.Contains(got, "order-service is wedged") {
		t.Error("assistant text leaked into the observed text")
	}
	eq(t, GroundingGaps("`default/order-service`", h, ""), []string{"order-service"})
}

func TestNoCitedNamesAndAnEmptyHistoryAreBothQuiet(t *testing.T) {
	eq(t, gaps("no alerts are firing right now", "", pods), nil)
	eq(t, gaps("check `sample-apps/checkout-gateway`", ""), []string{"sample-apps", "checkout-gateway"})
}

func TestANameIsReportedOnce(t *testing.T) {
	eq(t, gaps("`orders-api` failed; `orders-api` again; see `sample-apps/orders-api`", "", pods), []string{"orders-api"})
}

func TestADurationOrQuantityIsNotAResourceName(t *testing.T) {
	for _, q := range []string{"1.5s", "30s", "2m30s", "100m", "0.5s", "v1.2.3"} {
		eq(t, CitedNames(fmt.Sprintf("p99 latency is `%s` on the hot path.", q)), nil, q)
	}
}

func TestRealWorkloadNamesStillSurvive(t *testing.T) {
	eq(t, sorted(CitedNames("`sample-apps/orders-api` calls `checkout-gateway` behind `storefront-svc`.")),
		[]string{"checkout-gateway", "orders-api", "sample-apps", "storefront-svc"})
}

func TestAnElidedNameAnAPIGroupAndAFieldPathAreNotResourceClaims(t *testing.T) {
	eq(t, CitedNames("the pod `payments-api-...` restarted"), nil)
	eq(t, CitedNames("managed by `helm.toolkit.fluxcd.io` from `docker.io/library/nginx`"), nil)
	eq(t, CitedNames("raise `resources.requests.cpu`"), nil)
	eq(t, CitedNames("the Deployment `order-service` is missing"), []string{"order-service"})
}

func TestANameTheAlertCarriesIsEvidence(t *testing.T) {
	rca := "Pods `payments-0` through `payments-7` all crash on `DATABASE_URL`."
	eq(t, gaps(rca, "*Pods:* payments-0, payments-1, payments-7"), nil)
	if !slices.Contains(gaps(rca, ""), "payments-7") {
		t.Error("without the trigger payments-7 is a gap")
	}
}

func TestAPlaybookNameQuotedBackIsNotInvented(t *testing.T) {
	rca := "To confirm drift we would need `gitops-drift` tooling or `k8s_get_custom_resources`."
	if !slices.Contains(gaps(rca, ""), "gitops-drift") {
		t.Error("gitops-drift should be a gap")
	}
	eq(t, gaps(rca, "gitops-drift\npod-pending\nlog-alert"), nil)
}

func TestATwoPartManifestFieldPathIsNotAResourceName(t *testing.T) {
	eq(t, gaps("the pod requests `requests.cpu` of 64", ""), nil)
	eq(t, gaps("`resources.requests.cpu` is the field", ""), nil)
	eq(t, gaps("`spec.replicas` is 3", ""), nil)
	eq(t, gaps("pod `orders-api-7d9f-x2k` is unready", ""), []string{"orders-api-7d9f-x2k"})
}

func TestClusterWideScopeLabelIsNotACitedName(t *testing.T) {
	eq(t, CitedNames("• *Fact:* 3 alerts active — _alertmanager_get_alerts_ `cluster-wide`\n• `checkout-gateway` restarted"), []string{"checkout-gateway"})
}

func TestDockerRegistryIsKubectlVocabularyNotAName(t *testing.T) {
	a := "1. *Immediate:* Create a `docker-registry` secret with valid credentials and reference it in `checkout-gateway`'s `imagePullSecrets`."
	eq(t, CitedNames(a), []string{"checkout-gateway"})
	eq(t, gaps("`docker-registry-proxy` is down", ""), []string{"docker-registry-proxy"})
}

func TestAFieldPathWithAHyphenatedLeafIsNotACitedName(t *testing.T) {
	eq(t, CitedNames("raise `resources.limits.ephemeral-storage` on `thumbnailer-cache`"), []string{"thumbnailer-cache"})
	eq(t, CitedNames("`spec.template.spec.node-selector` and `metadata.labels.app-name`"), nil)
}

// JS counts a backtick span's length in UTF-16 units; the regex window is {1,120}. Expected values
// were checked against the TS regex.
func TestBacktickSpanWindowIsUTF16Units(t *testing.T) {
	// 61 emoji are 122 units: the span is over the window, so its closing backtick opens the next one
	eq(t, CitedNames("`"+repeat("😀", 61)+"`orders-api` tail`"), []string{"orders-api"})
	// 60 emoji are exactly 120: a span, so `orders-api` is then outside any pair
	eq(t, CitedNames("`"+repeat("😀", 60)+"`orders-api` tail`"), nil)
	eq(t, CitedNames("`"+repeat("a", 121)+"` `orders-api`"), nil)
	eq(t, CitedNames("`"+repeat("b", 121)+"`orders-api` tail`"), []string{"orders-api"})
}

func repeat(s string, n int) string {
	out := ""
	for range n {
		out += s
	}
	return out
}
