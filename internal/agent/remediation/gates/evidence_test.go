package gates

import (
	"reflect"
	"strings"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func sp(s string) *string { return &s }

func mkProp(action, ns, name string, tp map[string]any) Proposal {
	m := map[string]any{"namespace": ns, "name": name}
	for k, v := range tp {
		m[k] = v
	}
	return Proposal{Action: action, Namespace: ns, Name: name, ToolParams: m}
}

func quarantineProp(over map[string]any) Proposal {
	p := mkProp("k8s_scale", "app", "orders-api", map[string]any{"kind": "deployment", "replicas": 0})
	for k, v := range over {
		p.ToolParams[k] = v
	}
	p.Quarantine = true
	return p
}

func measured(key string) *string {
	return sp(`{"idleworkloads":[{"key":"` + key + `","kind":"deployment","namespace":"app","workload":"orders-api","replicas":2,"cpup95below":"2m"}]}`)
}

func TestQuarantineFailsClosed(t *testing.T) {
	if r := QuarantineRefusal(quarantineProp(nil), measured("app/deployment/orders-api")); r != "" {
		t.Fatal(r)
	}
	mustContain(t, QuarantineRefusal(quarantineProp(nil), sp("some other tool output about app/orders-api")), "refused", "idleWorkloads", `window: "24h"`)
	for _, o := range []*string{measured("app/deployment/checkout-gateway"), measured("other-ns/deployment/orders-api")} {
		if QuarantineRefusal(quarantineProp(nil), o) == "" {
			t.Fatal(*o)
		}
	}
	if QuarantineRefusal(quarantineProp(map[string]any{"kind": "statefulset"}), measured("app/deployment/orders-api")) == "" {
		t.Fatal("kind")
	}
	if cut := (*measured("app/deployment/orders-api"))[:30]; QuarantineRefusal(quarantineProp(nil), &cut) == "" {
		t.Fatal("truncated result accepted")
	}
	mustContain(t, QuarantineRefusal(quarantineProp(nil), nil), "no conversation to read one from")
}

func TestQuarantineIsInvisibleToOtherProposals(t *testing.T) {
	if QuarantineRefusal(mkProp("k8s_scale", "app", "orders-api", map[string]any{"kind": "deployment", "replicas": 3}), nil) != "" ||
		QuarantineRefusal(mkProp("k8s_rollout_restart", "app", "orders-api", nil), nil) != "" {
		t.Fatal("gated")
	}
}

func TestQuarantineKindDefaultsToDeployment(t *testing.T) {
	p := quarantineProp(nil)
	delete(p.ToolParams, "kind")
	if QuarantineRefusal(p, measured("app/deployment/orders-api")) != "" {
		t.Fatal("no kind means deployment")
	}
}

func orphanProp(over map[string]any) Proposal {
	tp := map[string]any{"kind": "configmap"}
	for k, v := range over {
		tp[k] = v
	}
	return mkProp("k8s_delete_orphan", "sample-apps", "leftover-config", tp)
}

func scanned(keys ...string) *string {
	return sp(`{"orphankeys":["` + strings.Join(keys, `","`) + `"]}`)
}

func TestOrphanDeleteNeedsTheScan(t *testing.T) {
	if OrphanDeleteRefusal(orphanProp(nil), scanned("sample-apps/configmap/leftover-config")) != "" {
		t.Fatal("flagged")
	}
	mustContain(t, OrphanDeleteRefusal(orphanProp(nil), scanned("sample-apps/configmap/something-else")), "refused", "orphanKeys", "Run the scan on that namespace first", "Flux or Helm")
	declared := sp(`{"findings":[{"kind":"ConfigMap","namespace":"sample-apps","name":"leftover-config","managedby":"flux"}],"orphankeys":[]}`)
	if OrphanDeleteRefusal(orphanProp(nil), declared) == "" {
		t.Fatal("findings are not orphanKeys")
	}
	if OrphanDeleteRefusal(orphanProp(nil), scanned("sample-apps/service/leftover-config")) == "" || OrphanDeleteRefusal(orphanProp(nil), scanned("other-ns/configmap/leftover-config")) == "" {
		t.Fatal("kind and namespace must match")
	}
	mustContain(t, OrphanDeleteRefusal(orphanProp(nil), nil), "no conversation to read one from")
	if OrphanDeleteRefusal(mkProp("k8s_rollout_restart", "app", "api", nil), nil) != "" {
		t.Fatal("other actions")
	}
}

func TestBackupFromNeverFails(t *testing.T) {
	got, ok := BackupFrom(`{"action":"delete_orphan","backupManifest":{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"leftover-config"}}}`)
	want := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "leftover-config"}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatal(got, ok)
	}
	for _, bad := range []string{"", "not json", "{}", `{"backupManifest":null}`, `{"backupManifest":"a string"}`, `{"backupManifest":[]}`} {
		if m, ok := BackupFrom(bad); ok || m != nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestTargetKeyPrefixesTheCluster(t *testing.T) {
	cases := []struct{ a, ns, n, c, want string }{
		{"restart", "Default", "Web", "", "restart:default/web"},
		{"restart", "default", "web", "stg", "stg:restart:default/web"},
		{"k8s_scale", "sample-apps", "Orders-API", "", "k8s_scale:sample-apps/orders-api"},
		{"k8s_scale", "NS", "N", "DEV", "dev:k8s_scale:ns/n"},
	}
	for _, c := range cases {
		if got := TargetKey(c.a, c.ns, c.n, c.c); got != c.want {
			t.Errorf("%v: %q", c, got)
		}
	}
}

func restartProp(ns, name string) Proposal { return mkProp("k8s_rollout_restart", ns, name, nil) }

func TestUngroundedTargetRefused(t *testing.T) {
	listing := sp(`[{"name":"api-gateway"},{"name":"payments-api"},{"name":"api-worker"}]`)
	mustContain(t, UngroundedTargetRefusal(restartProp("bench-c06", "bench-api"), listing, nil), "appears in no tool result")
	if UngroundedTargetRefusal(restartProp("bench-c06", "payments-api"), listing, nil) != "" ||
		UngroundedTargetRefusal(restartProp("bench-c06", "checkout"), sp("no pods found"), map[string]string{"deployment": "checkout"}) != "" ||
		UngroundedTargetRefusal(restartProp("bench-c06", "api-worker"), sp("api-worker-7d9f4c5b8-zx8k2  Running"), nil) != "" {
		t.Fatal("grounded")
	}
	if UngroundedTargetRefusal(restartProp("bench-c06", "bench-api"), nil, nil) != "" {
		t.Fatal("no thread, no refusal")
	}
}

func TestReplicaSetNamedAsDeploymentIsRefused(t *testing.T) {
	pods := sp("payments-api-c5ccb5f74-w46rd   0/1   CrashLoopBackOff")
	mustContain(t, UngroundedTargetRefusal(restartProp("bench-c06", "payments-api-c5ccb5f74"), pods, nil), "ReplicaSet", "`bench-c06/payments-api`")
	if UngroundedTargetRefusal(restartProp("bench-c06", "payments-api"), pods, nil) != "" {
		t.Fatal("the Deployment itself passes")
	}
	if UngroundedTargetRefusal(restartProp("bench-c06", "svc-bcdfgh"), sp("svc-bcdfgh-7d9f8b6c5-x2x9k   Running"), nil) != "" {
		t.Fatal("hash-like deployment name")
	}
}

func TestNamespaceNamedWorkloadIsNotGroundedByNamespace(t *testing.T) {
	p := restartProp("bench-c01", "bench-c01")
	pods := sp(`[{"name":"web-6b747db7c9-zwdcv","namespace":"bench-c01","ready":true}]` + "\nbench-c01/web-6b747db7c9-zwdcv")
	mustContain(t, UngroundedTargetRefusal(p, pods, map[string]string{"namespace": "bench-c01", "alertname": "KubePodNotReady"}), "appears in no tool result")
	for _, o := range []string{`[{"name":"bench-c01-7d9f4c5b8-zx8k2","namespace":"bench-c01"}]`, `{"name":"bench-c01","namespace":"bench-c01","kind":"Deployment"}`} {
		if UngroundedTargetRefusal(p, &o, nil) != "" {
			t.Fatal(o)
		}
	}
	if UngroundedTargetRefusal(p, sp(""), map[string]string{"deployment": "bench-c01", "namespace": "bench-c01"}) != "" {
		t.Fatal("label")
	}
}

func TestOfferMismatch(t *testing.T) {
	wrong := mkProp("k8s_delete_orphan", "default", "unsueddd", nil)
	right := mkProp("k8s_delete_orphan", "bench-c09", "bench-c09-cache", nil)
	offer := "delete `bench-c09/Service/bench-c09-cache`"
	mustContain(t, OfferMismatchRefusal(wrong, offer), "what was offered and agreed to")
	if OfferMismatchRefusal(right, offer) != "" || OfferMismatchRefusal(wrong, "") != "" || OfferMismatchRefusal(wrong, "clean up the stale things") != "" {
		t.Fatal("must pass")
	}
	img := "change container `prometheus-server` image to `quay.io/prometheus/prometheus:v3.15.1` in `monitoring/Deployment/monitoring-prometheus-server`"
	if OfferMismatchRefusal(mkProp("k8s_set_image", "monitoring", "monitoring-prometheus-server", nil), img) != "" {
		t.Fatal("the image is not the object")
	}
	mustContain(t, OfferMismatchRefusal(mkProp("k8s_set_image", "monitoring", "loki", nil), img), "monitoring/Deployment/monitoring-prometheus-server")
	if OfferMismatchRefusal(mkProp("k8s_set_image", "monitoring", "loki", nil), "set the image to `docker.io/library/nginx:1.27`") != "" {
		t.Fatal("an image names no object")
	}
}

func resize(ns, name, reason string) Proposal {
	p := mkProp("k8s_set_resources", ns, name, map[string]any{"memory_limit": "100Mi"})
	p.Reason = reason
	return p
}

func TestResourceFault(t *testing.T) {
	missing := sp(`{"pod":"payments-api-6d4c8f9b7-abc12","ready":false,"restarts":6}` + "\nError: config key DATABASE_TIMEOUT not found in ConfigMap payments-config")
	mustContain(t, ResourceFaultRefusal(resize("bench-a01", "payments-api", ""), missing), "no OOMKill, no throttling")
	oom := sp(`{"pod":"backend-api-7f6d5c4b3-xy789","lastState":{"terminated":{"reason":"OOMKilled","exitCode":137}}}`)
	if ResourceFaultRefusal(resize("ns", "backend-api", ""), oom) != "" || ResourceFaultRefusal(resize("ns", "w", ""), sp(`{"workload":"w","flags":["cpu_throttled","oom_risk"]}`)) != "" {
		t.Fatal("fault present")
	}
	if ResourceFaultRefusal(resize("ns", "w", ""), nil) != "" || ResourceFaultRefusal(restartProp("ns", "w"), missing) != "" {
		t.Fatal("fails open")
	}
	unbound := sp("warning failedscheduling 0/3 nodes are available: pod has unbound immediate persistentvolumeclaims. ledger")
	mustContain(t, ResourceFaultRefusal(resize("bench-a07", "ledger", ""), unbound), "no scheduling pressure")
	other := sp(`[{"metric":{"reason":"oomkilled"}}]` + "\n" + `[{"name":"cloudflared-deployment-5c6f46fd4f-ms62z","ready":true,"restarts":38}]`)
	mustContain(t, ResourceFaultRefusal(resize("default", "cloudflared-deployment", ""), other), "no OOMKill, no throttling")
}

func TestEphemeralStorageEvictionIsNotAResize(t *testing.T) {
	evicted := sp(`{"name":"thumbnailer-6c9f7b8d5-x2k4q","reason":"Evicted","message":"Pod ephemeral local storage usage exceeds the total limit of containers 50Mi."}`)
	mustContain(t, ResourceFaultRefusal(resize("bench-c13", "thumbnailer", "Increase ephemeral-storage limit from 50Mi to 100Mi"), nil), "ephemeral-storage limit")
	mustContain(t, ResourceFaultRefusal(resize("bench-c13", "thumbnailer", "raise the limit"), evicted), "cpu and memory only")
	memory := sp(`{"name":"thumbnailer-6c9f7b8d5-x2k4q","reason":"Evicted","message":"The node was low on resource: memory. Container thumbnailer was using 300Mi, exceeding its memory limit"}`)
	if ResourceFaultRefusal(resize("bench-c13", "thumbnailer", "raise the memory limit"), memory) != "" {
		t.Fatal("memory eviction")
	}
	both := sp(*evicted + "\nthumbnailer OOMKilled exit code 137")
	if ResourceFaultRefusal(resize("bench-c13", "thumbnailer", "raise the memory limit"), both) != "" {
		t.Fatal("mixed")
	}
}

func scaleProp(name string, replicas any) Proposal {
	return mkProp("k8s_scale", "sample-apps", name, map[string]any{"kind": "deployment", "replicas": replicas})
}

func TestScaleOut(t *testing.T) {
	loadgen := sp(`{"alert":"KubernetesContainerCPUThrottling","pod":"loadgen-7dfdc4d5f-8c5sx","container":"loadgen","throttled":"10.55%"}` + "\n" + `{"name":"orders-api-64859f979-j8lbh","phase":"Running","ready":true,"restarts":0}`)
	mustContain(t, ScaleOutRefusal(scaleProp("orders-api", 3), loadgen), "nothing in this investigation measures that workload as saturated", "Scaling `sample-apps/orders-api` to 3 is refused")
	mustContain(t, ScaleOutRefusal(scaleProp("checkout-gateway", float64(4)), loadgen), "refused")
	own := sp(`{"alert":"KubernetesContainerCPUThrottling","pod":"orders-api-64859f979-j8lbh","container":"orders-api","throttled":"31%"}`)
	backlog := sp(`{"queue":"settlement","workload":"settlement-worker","oldest_job":"310s","status":"not draining"}`)
	if ScaleOutRefusal(scaleProp("orders-api", 3), own) != "" || ScaleOutRefusal(scaleProp("settlement-worker", 3), backlog) != "" {
		t.Fatal("own saturation")
	}
	if ScaleOutRefusal(scaleProp("orders-api", 3), nil) == "" {
		t.Fatal("no thread refuses")
	}
	if ScaleOutRefusal(scaleProp("orders-api", 0), nil) != "" || ScaleOutRefusal(scaleProp("orders-api", float64(0)), nil) != "" || ScaleOutRefusal(restartProp("a", "b"), nil) != "" {
		t.Fatal("quarantine and other actions")
	}
}

func setImage(image string) Proposal {
	return mkProp("k8s_set_image", "sample-apps", "checkout-gateway", map[string]any{"kind": "deployment", "image": image})
}

const seenListing = `{"name":"checkout-gateway","containers":[{"name":"checkout-gateway","image":"docker.io/nvlannasik/checkout-gateway:latest"}]}`

func TestUnseenImage(t *testing.T) {
	obs := sp(seenListing)
	mustContain(t, UnseenImageRefusal(setImage("registry.example.com/checkout-gateway:v1.2"), obs, ""), "refused: no tool result in this thread shows that image")
	hist := sp(seenListing + "\nrevision 3: nvlannasik/checkout-gateway:1.4.0")
	for _, im := range []string{"nvlannasik/checkout-gateway:1.4.0", "docker.io/nvlannasik/checkout-gateway:1.4.0"} {
		if UnseenImageRefusal(setImage(im), hist, "") != "" {
			t.Fatal(im)
		}
	}
	// the tag the user named, on a repository the cluster runs
	if UnseenImageRefusal(setImage("nvlannasik/checkout-gateway:v1.3"), obs, "change the image tag to v1.3") != "" ||
		UnseenImageRefusal(setImage("nvlannasik/checkout-gateway:v1.4"), obs, "change the image tag to v1.3") == "" ||
		UnseenImageRefusal(setImage("registry.example.com/checkout-gateway:v1.3"), obs, "change the image tag to v1.3") == "" {
		t.Fatal("user tag")
	}
	if UnseenImageRefusal(setImage("nvlannasik/checkout-gateway:v2"), nil, "") == "" || UnseenImageRefusal(setImage("nvlannasik/checkout-gateway:v2"), nil, "set image to nvlannasik/checkout-gateway:v2") != "" {
		t.Fatal("no thread")
	}
	if UnseenImageRefusal(restartProp("a", "b"), nil, "") != "" {
		t.Fatal("other actions")
	}
}

func TestDockerHubSpellingsAreOneImage(t *testing.T) {
	short := sp(`{"containers":[{"name":"web","image":"nginx:alpine"}]}`)
	for _, sp := range []string{"nginx:alpine", "library/nginx:alpine", "docker.io/library/nginx:alpine", "index.docker.io/library/nginx:alpine"} {
		if UnseenImageRefusal(setImage(sp), short, "") != "" {
			t.Fatal(sp)
		}
	}
	if UnseenImageRefusal(setImage("nginx:alpine"), sp(`{"containers":[{"image":"docker.io/library/nginx:alpine"}]}`), "") != "" {
		t.Fatal("bare against qualified")
	}
	if UnseenImageRefusal(setImage("docker.io/library/nginx:1.27"), short, "") == "" {
		t.Fatal("a different tag is still ungrounded")
	}
	if UnseenImageRefusal(setImage("nginx:alpine"), sp(`{"image":"myregistry.com/library/nginx:alpine"}`), "") != "" {
		t.Fatal("recorded looseness")
	}
}

func userMsg(text string) wire.Message {
	return wire.Message{Role: "user", Content: wire.Content{Text: text}}
}

func TestMentionedTextKeepsWhatThePersonTyped(t *testing.T) {
	marker := func(t string) string {
		return "[USER MESSAGE — conversation mode by default: answer directly in Slack mrkdwn.]\n" + t
	}
	h := []wire.Message{
		userMsg(marker("change prometheus image tag to v3.15.1")),
		{Role: "assistant", Content: wire.Content{Text: "☸ Which one?"}},
		userMsg("[Cluster: stg] note\n\n" + marker("on stg cluster")),
		userMsg("Past incident root cause: set image to registry.example.com/x:v1.2"),
		result("t", "quay.io/prometheus/prometheus:v3.13.0"),
	}
	said := MentionedText(h)
	if said != "change prometheus image tag to v3.15.1\non stg cluster" {
		t.Fatalf("%q", said)
	}
	p := mkProp("k8s_set_image", "monitoring", "monitoring-prometheus-server", map[string]any{"kind": "deployment", "image": "quay.io/prometheus/prometheus:v3.15.1"})
	if UnseenImageRefusal(p, sp("quay.io/prometheus/prometheus:v3.13.0"), "on stg cluster\n"+said) != "" {
		t.Fatal("grounded by the person's earlier words")
	}
}

func TestIntReplicasCountAsNumbers(t *testing.T) {
	if ScaleOutRefusal(scaleProp("orders-api", 0), nil) != "" {
		t.Fatal("int 0 is a quarantine")
	}
	mustContain(t, ScaleOutRefusal(scaleProp("orders-api", 3), nil), "to 3 is refused")
}
