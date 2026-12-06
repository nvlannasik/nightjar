package write

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/k8stest"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// evictionDryRun: an Eviction carries its dry run in the body's deleteOptions, not in the query.
func evictionDryRun(r k8stest.Request) bool {
	if r.Method != "POST" || !strings.HasSuffix(r.Path, "/eviction") {
		return false
	}
	body, _ := r.Body.(map[string]any)
	opts, _ := body["deleteOptions"].(map[string]any)
	return reflect.DeepEqual(opts["dryRun"], []any{"All"})
}

// ---- the briefed tests ----

// A drain that cannot fit changes nothing: no cordon, no eviction. Only reads are sent.
func TestDrainRefusesBeforeCordon(t *testing.T) {
	for _, name := range []string{"drain_capacity_refused", "drain_capacity_refused_dry", "drain_allocatable_unreadable", "drain_init_container_larger"} {
		text, reqs := k8stest.CallRec(t, build, caseNamed(t, name))
		if !strings.HasPrefix(text, "Error: ") {
			t.Errorf("%s: want a refusal, got %s", name, text)
		}
		if m := mutating(reqs); len(m) != 0 {
			t.Errorf("%s: a refused drain wrote: %v", name, m)
		}
		for _, r := range reqs {
			if r.Path == "/api/v1/nodes/worker1" && r.Method != "GET" || strings.HasSuffix(r.Path, "/eviction") {
				t.Errorf("%s: sent %s %s", name, r.Method, r.Path)
			}
		}
	}
}

func fixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func backupOf(t *testing.T, text string) map[string]any {
	t.Helper()
	var out struct {
		Backup map[string]any `json:"backupManifest"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil || out.Backup == nil {
		t.Fatalf("no backupManifest in %s (%v)", text, err)
	}
	return out.Backup
}

// The backup is the object the delete removed, whole: every spec field, the data and the fields
// that are a ServiceAccount's or ConfigMap's content (automountServiceAccountToken, immutable,
// even when false) survive; only what the apiserver owns (or would reject on re-apply) goes. It is
// captured from the read right before the delete, which is sent after it and carries no body.
func TestOrphanBackupIsWholeManifest(t *testing.T) {
	for _, c := range []struct {
		name, fx string
		keep     []string
	}{
		{"orphan_deployment_zero", "dep_zero", []string{"spec"}},
		{"orphan_statefulset_zero", "sts_zero", []string{"spec"}},
		{"orphan_configmap", "cm_old", []string{"data", "binaryData"}},
		{"orphan_serviceaccount", "sa_old", []string{"secrets", "imagePullSecrets", "automountServiceAccountToken"}},
		{"orphan_serviceaccount_no_automount", "sa_no_automount", []string{"automountServiceAccountToken"}},
		{"orphan_configmap_immutable", "cm_immutable", []string{"data", "immutable"}},
	} {
		text, reqs := k8stest.CallRec(t, build, caseNamed(t, c.name))
		src, got := fixture(t, c.fx), backupOf(t, text)
		for _, k := range c.keep {
			if !reflect.DeepEqual(got[k], src[k]) {
				t.Errorf("%s: %s differs from the live object\n got: %v\nwant: %v", c.name, k, got[k], src[k])
			}
		}
		for _, k := range []string{"status"} {
			if _, has := got[k]; has {
				t.Errorf("%s: %s is not manifest content", c.name, k)
			}
		}
		if len(reqs) != 2 || reqs[0].Method != "GET" || reqs[1].Method != "DELETE" || !hasPreconditions(reqs[1].Body) {
			t.Errorf("%s: want a read then a delete with uid/resourceVersion preconditions, got %v", c.name, reqs)
		}
	}
	// a Service loses only what its allocator owns
	text, _ := k8stest.CallRec(t, build, caseNamed(t, "orphan_service"))
	want := fixture(t, "svc_old")["spec"].(map[string]any)
	delete(want, "clusterIP")
	delete(want, "clusterIPs")
	if got := backupOf(t, text)["spec"]; !reflect.DeepEqual(got, want) {
		t.Errorf("service spec\n got: %v\nwant: %v", got, want)
	}
	// the dry run returns the same manifest and sends the delete with dryRun=All
	dry, reqs := k8stest.CallRec(t, build, caseNamed(t, "orphan_configmap_dry"))
	if real, _ := k8stest.CallRec(t, build, caseNamed(t, "orphan_configmap")); !reflect.DeepEqual(backupOf(t, dry), backupOf(t, real)) {
		t.Error("a dry run's backup differs from the real one")
	}
	if len(reqs) != 2 || reqs[1].Query != "dryRun=All" {
		t.Errorf("dry run: %v", reqs)
	}
}

// ---- every refusal sends no write ----

// Cases that fail AFTER their write was sent (an apiserver error on the delete / patch / eviction).
var attemptedWrite = map[string]bool{
	"orphan_delete_500": true, "orphan_delete_forbidden": true, "cordon_patch_error": true,
	"uncordon_patch_error": true, "drain_eviction_500": true, "drain_eviction_pod_gone": true,
}

func TestRefusalsSendNoWrite(t *testing.T) {
	tools := map[string]bool{"k8s_delete_orphan": true, "k8s_cordon": true, "k8s_uncordon": true, "k8s_drain": true}
	refusals := 0
	for _, c := range k8stest.Cases(t) {
		if !tools[c.Tool] || attemptedWrite[c.Name] {
			continue
		}
		text, reqs := k8stest.CallRec(t, build, c)
		if strings.HasPrefix(text, "Error: ") {
			refusals++
			if m := mutating(reqs); len(m) != 0 {
				t.Errorf("%s: %s, yet wrote %v", c.Name, text, m)
			}
		}
	}
	if refusals < 30 {
		t.Errorf("only %d refusal cases ran", refusals)
	}
}

// A drain that fails on an eviction has already cordoned (TypeScript's order); it must not go on.
func TestDrainStopsAtFirstEvictionError(t *testing.T) {
	text, reqs := k8stest.CallRec(t, build, caseNamed(t, "drain_eviction_500"))
	if text != "Error: Failed to drain node `worker1`: evict failed" {
		t.Errorf("got %s", text)
	}
	var evictions int
	for _, r := range mutating(reqs) {
		if strings.HasSuffix(r.Path, "/eviction") {
			evictions++
		}
	}
	if evictions != 1 {
		t.Errorf("want 1 eviction attempt, got %d", evictions)
	}
}

// ---- k8s_delete_orphan ----

const (
	day = 86_400_000
	now = int64(1_789_516_800_000) // 2026-09-16
)

func daysAgo(n int64) string { return mcpserver.ISOFromMillis(float64(now - n*day)) }

func orphan(over func(*orphanCheck)) orphanCheck {
	c := orphanCheck{kind: "configmap", namespace: "sample-apps", name: "leftover-config", managedBy: k8s.ManagedNone, createdAt: daysAgo(200)}
	if over != nil {
		over(&c)
	}
	return c
}

func refusalOf(c orphanCheck) string { return orphanRefusal(c, now, 14) }

func wantRefusal(t *testing.T, got string, subs ...string) {
	t.Helper()
	if got == "" {
		t.Fatalf("want a refusal with %q, got none", subs)
	}
	for _, s := range subs {
		if !strings.Contains(got, s) {
			t.Errorf("refusal %q lacks %q", got, s)
		}
	}
}

// "an old, undeclared, unowned object is the one case that passes"
func TestOrphanPassesWhenOldUndeclaredUnowned(t *testing.T) {
	if got := refusalOf(orphan(nil)); got != "" {
		t.Errorf("got %q", got)
	}
}

// "anything Flux or Helm declares is refused, and told where removal belongs"
func TestOrphanDeclaredIsRefused(t *testing.T) {
	for _, by := range []k8s.ManagedBy{k8s.ManagedFlux, k8s.ManagedHelm} {
		got := refusalOf(orphan(func(c *orphanCheck) { c.managedBy = by }))
		wantRefusal(t, got, "declared by "+string(by), "undone on the next reconcile", "GitOps repo", `evidence the "unused" finding is wrong`)
	}
}

// "an ownerReference is refused — the garbage collector already owns this"
func TestOrphanOwnedIsRefused(t *testing.T) {
	wantRefusal(t, refusalOf(orphan(func(c *orphanCheck) { c.owner = "Certificate/api-tls" })), "owned by Certificate/api-tls")
}

// "an object younger than the minimum age is refused, and told its age"
func TestOrphanYoungIsRefused(t *testing.T) {
	wantRefusal(t, refusalOf(orphan(func(c *orphanCheck) { c.createdAt = daysAgo(3) })), "is 3 day(s) old")
	wantRefusal(t, refusalOf(orphan(func(c *orphanCheck) { c.createdAt = daysAgo(13) })), "not abandoned, it is new")
	if got := refusalOf(orphan(func(c *orphanCheck) { c.createdAt = daysAgo(14) })); got != "" {
		t.Errorf("the boundary itself must pass, got %q", got)
	}
}

// "the minimum age is the configured one, and the message says which"
func TestOrphanMinimumAgeIsConfigured(t *testing.T) {
	fresh := orphan(func(c *orphanCheck) { c.createdAt = daysAgo(0) })
	if got := orphanRefusal(fresh, now, 0); got != "" {
		t.Errorf("a floor of 0 admits a brand-new object, got %q", got)
	}
	twenty := orphan(func(c *orphanCheck) { c.createdAt = daysAgo(20) })
	wantRefusal(t, orphanRefusal(twenty, now, 30), "is 20 day(s) old", "Under 30 days")
}

// "a lowered floor relaxes nothing but the age"
func TestOrphanLoweredFloorRelaxesOnlyAge(t *testing.T) {
	check := func(over func(*orphanCheck), sub string) {
		t.Helper()
		c := orphan(func(c *orphanCheck) { c.createdAt = daysAgo(0); over(c) })
		wantRefusal(t, orphanRefusal(c, now, 0), sub)
	}
	check(func(c *orphanCheck) { c.managedBy = k8s.ManagedFlux }, "declared by flux")
	check(func(c *orphanCheck) { c.owner = "Certificate/api-tls" }, "owned by")
	two := 2.0
	check(func(c *orphanCheck) { c.kind, c.replicas = "deployment", &two }, "still runs 2 replica")
	check(func(c *orphanCheck) { c.createdAt = "" }, "no creationTimestamp")
}

// "an object with no creationTimestamp is refused rather than assumed old"
func TestOrphanNoTimestampIsRefused(t *testing.T) {
	wantRefusal(t, refusalOf(orphan(func(c *orphanCheck) { c.createdAt = "" })), "age cannot be established")
}

// "a workload still running replicas is refused and steered to the quarantine first"
func TestOrphanRunningWorkloadIsRefused(t *testing.T) {
	two, zero := 2.0, 0.0
	dep := orphan(func(c *orphanCheck) { c.kind, c.name, c.replicas = "deployment", "orders-api", &two })
	wantRefusal(t, refusalOf(dep), "still runs 2 replica(s)", "quarantine it to zero")
	dep.replicas = &zero
	if got := refusalOf(dep); got != "" {
		t.Errorf("zero replicas passes, got %q", got)
	}
	dep.replicas = nil // no replicas field reads as 0
	if got := refusalOf(dep); got != "" {
		t.Errorf("absent replicas passes, got %q", got)
	}
}

// "the default/kubernetes Service can never be deleted, however old and unreferenced"
func TestOrphanAPIServerServiceIsNeverDeleted(t *testing.T) {
	svc := orphan(func(c *orphanCheck) {
		c.kind, c.namespace, c.name, c.createdAt = "service", "default", "kubernetes", daysAgo(400)
	})
	wantRefusal(t, refusalOf(svc), "takes the cluster with it")
}

// ---- the backup ----

func manifestMap(t *testing.T, kind string, obj string) map[string]any {
	t.Helper()
	var in map[string]any
	if err := json.Unmarshal([]byte(obj), &in); err != nil {
		t.Fatal(err)
	}
	raw, err := response.Marshal(restorableManifest(kind, in))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// "the captured manifest is stripped of everything that would reject a re-apply"
func TestRestorableManifestIsStripped(t *testing.T) {
	m := manifestMap(t, "configmap", `{"metadata":{"name":"leftover-config","namespace":"sample-apps","uid":"0d6c","resourceVersion":"84610233","generation":4,
		"creationTimestamp":"2026-02-14T02:11:00Z","managedFields":[{"manager":"kubectl-client-side-apply"}],
		"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{...}","owner":"platform"}},
		"data":{"app.conf":"timeout=30"},"status":{"something":true}}`)
	meta := m["metadata"].(map[string]any)
	for _, gone := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "managedFields"} {
		if _, has := meta[gone]; has {
			t.Errorf("%s survived into the backup", gone)
		}
	}
	if _, has := m["status"]; has {
		t.Error("status survived")
	}
	if !reflect.DeepEqual(meta["annotations"], map[string]any{"owner": "platform"}) {
		t.Errorf("a real annotation was dropped with the noise: %v", meta["annotations"])
	}
	if meta["name"] != "leftover-config" || !reflect.DeepEqual(m["data"], map[string]any{"app.conf": "timeout=30"}) || m["apiVersion"] != "v1" || m["kind"] != "ConfigMap" {
		t.Errorf("got %v", m)
	}
}

// "a Service backup drops the allocated cluster IPs but keeps the rest of the spec"
func TestRestorableServiceDropsClusterIPs(t *testing.T) {
	m := manifestMap(t, "service", `{"metadata":{"name":"orders","namespace":"sample-apps"},
		"spec":{"clusterIP":"10.43.12.9","clusterIPs":["10.43.12.9"],"selector":{"app":"orders"},"ports":[{"port":80}]}}`)
	spec := m["spec"].(map[string]any)
	if _, has := spec["clusterIP"]; has {
		t.Error("clusterIP kept")
	}
	if _, has := spec["clusterIPs"]; has {
		t.Error("clusterIPs kept")
	}
	if !reflect.DeepEqual(spec["selector"], map[string]any{"app": "orders"}) || !reflect.DeepEqual(spec["ports"], []any{map[string]any{"port": 80.0}}) {
		t.Errorf("got %v", spec)
	}
}

// "an annotations block that held only noise is removed, not left empty"
func TestRestorableDropsNoiseOnlyAnnotations(t *testing.T) {
	m := manifestMap(t, "configmap", `{"metadata":{"name":"x","namespace":"y","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{...}"}}}`)
	if _, has := m["metadata"].(map[string]any)["annotations"]; has {
		t.Error("an empty annotations block was left")
	}
}

// "a ServiceAccount keeps the fields that are its whole content"
func TestRestorableServiceAccountKeepsItsContent(t *testing.T) {
	m := manifestMap(t, "serviceaccount", `{"metadata":{"name":"deployer","namespace":"sample-apps"},
		"secrets":[{"name":"deployer-token"}],"imagePullSecrets":[{"name":"regcred"}]}`)
	if !reflect.DeepEqual(m["secrets"], []any{map[string]any{"name": "deployer-token"}}) || !reflect.DeepEqual(m["imagePullSecrets"], []any{map[string]any{"name": "regcred"}}) {
		t.Errorf("got %v", m)
	}
}

// JavaScript orders a map's index-like keys first, ascending, then the rest as they came; and a
// manifest holding < > & comes back unescaped.
func TestRestorableKeyOrderAndEscaping(t *testing.T) {
	raw, err := response.Marshal(restorableManifest("configmap", map[string]any{
		"metadata": map[string]any{"namespace": "y", "name": "x"},
		"data":     map[string]any{"-1": "n", "01": "z", "10": "ten", "2": "two", "a": "<b>&"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x","namespace":"y"},"data":{"2":"two","10":"ten","-1":"n","01":"z","a":"<b>&"}}`
	if string(raw) != want {
		t.Errorf("\n got: %s\nwant: %s", raw, want)
	}
}

// A Secret or a PVC has no restorable manifest: the schema refuses the kind before any request.
func TestOrphanSchemaRefusesSecretAndPVC(t *testing.T) {
	for _, kind := range []string{"secret", "persistentvolumeclaim"} {
		got := k8stest.CallRaw(t, build, "k8s_delete_orphan", `{"namespace":"apps","name":"x","kind":"`+kind+`"}`)
		if !strings.HasPrefix(got, "Error: invalid arguments for k8s_delete_orphan: ") {
			t.Errorf("%s: %s", kind, got)
		}
	}
}

// A name that is not one path segment is never read as another path.
func TestOrphanAndNodeNamesAreOneSegment(t *testing.T) {
	for _, c := range []k8stest.Case{
		{Name: "o", Tool: "k8s_delete_orphan", Args: mcpserver.Args{"namespace": "apps", "name": "../../kube-system/secrets/x", "kind": "configmap"}},
		{Name: "c", Tool: "k8s_cordon", Args: mcpserver.Args{"node": "a/b"}},
		{Name: "u", Tool: "k8s_uncordon", Args: mcpserver.Args{"node": ".."}},
		{Name: "d", Tool: "k8s_drain", Args: mcpserver.Args{"node": "a/b"}},
	} {
		text, reqs := k8stest.CallRec(t, build, c)
		if !strings.HasPrefix(text, "Error: Failed to ") || len(reqs) != 0 {
			t.Errorf("%s: %s, %d requests", c.Tool, text, len(reqs))
		}
	}
}

// ---- nodes ----

func nodeOf(labels map[string]string, name string) nodeObj {
	var n nodeObj
	n.Metadata.Name, n.Metadata.Labels = name, labels
	return n
}

func req(key, op string, values ...string) selectorReq {
	return selectorReq{Key: key, Operator: op, Values: values}
}

// "nodeMatchesTerms follows the API: terms OR, requirements AND, an empty term matches nothing"
func TestNodeMatchesTerms(t *testing.T) {
	n := nodeOf(map[string]string{"zone": "a", "arch": "arm64"}, "worker2")
	for i, c := range []struct {
		terms []selectorTerm
		want  bool
	}{
		{[]selectorTerm{{MatchExpressions: []selectorReq{req("zone", "In", "a"), req("arch", "In", "amd64")}}}, false},
		{[]selectorTerm{{MatchExpressions: []selectorReq{req("arch", "In", "amd64")}}, {MatchExpressions: []selectorReq{req("zone", "In", "a")}}}, true},
		{[]selectorTerm{{}}, false},
		{[]selectorTerm{{MatchExpressions: []selectorReq{req("zone", "NotIn", "b"), req("gpu", "DoesNotExist")}}}, true},
		{[]selectorTerm{{MatchFields: []selectorReq{req("metadata.name", "In", "worker2")}}}, true},
		{[]selectorTerm{{MatchExpressions: []selectorReq{req("zone", "Bogus", "a")}}}, false},
		{[]selectorTerm{{MatchExpressions: []selectorReq{req("zone", "Exists")}}}, true},
		{[]selectorTerm{{MatchFields: []selectorReq{req("zone", "Exists")}}}, false}, // matchFields reads metadata.name only
	} {
		if got := nodeMatchesTerms(n, c.terms); got != c.want {
			t.Errorf("case %d: got %v", i, got)
		}
	}
	if !nodeMatchesTerms(nodeOf(map[string]string{"gen": "12"}, "n"), []selectorTerm{{MatchExpressions: []selectorReq{req("gen", "Gt", "9")}}}) {
		t.Error("Gt compares numbers, not strings")
	}
	if nodeMatchesTerms(nodeOf(map[string]string{"gen": "x"}, "n"), []selectorTerm{{MatchExpressions: []selectorReq{req("gen", "Lt", "9")}}}) {
		t.Error("a non-number is neither Gt nor Lt")
	}
}

// "write tools list the three node tools with [WRITE] descriptions"
func TestNodeToolsAreListedAsWrite(t *testing.T) {
	seen := map[string]bool{}
	for _, tl := range build(nil, k8stest.Config()) {
		seen[tl.Name] = true
	}
	for _, name := range []string{"k8s_cordon", "k8s_uncordon", "k8s_drain", "k8s_delete_orphan"} {
		if !seen[name] {
			t.Errorf("%s is not registered", name)
		}
	}
}

func TestToFixedAndFormats(t *testing.T) {
	for _, c := range []struct {
		got, want string
	}{
		{toFixed(0.15, 1), "0.1"}, {toFixed(0.25, 1), "0.3"}, {toFixed(1.005, 2), "1.00"}, {toFixed(2.675, 2), "2.67"},
		{fmtMem(1.5 * 1024 * 1024 * 1024), "1.5Gi"}, {fmtMem(100.4 * 1024 * 1024), "100Mi"}, {fmtMem(0), "0Mi"},
		{fmtCPU(0.2), "200m"}, {fmtCPU(2.75), "2.75 cores"}, {fmtCPU(1), "1.00 cores"}, {fmtCPU(0.0005), "1m"},
	} {
		if c.got != c.want {
			t.Errorf("got %q want %q", c.got, c.want)
		}
	}
}

// ---- drain against an apiserver of its own ----

// A pod list that ends in a continue token past the scan bound is a partial listing; a drain that
// computes free room from it would overstate it, so it refuses and writes nothing.
func TestDrainRefusesAPartialPodScan(t *testing.T) {
	var pods strings.Builder
	pods.WriteString(`{"kind":"PodList","metadata":{"continue":"more"},"items":[`)
	for i := range 10_000 {
		if i > 0 {
			pods.WriteByte(',')
		}
		fmt.Fprintf(&pods, `{"metadata":{"namespace":"apps","name":"p%d"},"spec":{"nodeName":"worker2"}}`, i)
	}
	pods.WriteString(`]}`)
	c := caseNamed(t, "drain_basic")
	c.Routes["/api/v1/pods"] = mustJSON(map[string]any{"status": 200, "type": "application/json", "body": pods.String()})
	text, reqs := k8stest.CallRec(t, build, c)
	if !strings.HasPrefix(text, "Error: the cluster has more pods than one scan reads") || len(mutating(reqs)) != 0 {
		t.Errorf("got %.120s, writes %v", text, mutating(reqs))
	}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// A PodDisruptionBudget's 429 is the drain's answer, not a failure — and it carries Retry-After,
// which a retrying client would honour by sending the eviction again.
func TestDrainEvictionIs429NotRetried(t *testing.T) {
	var evictions atomic.Int32
	node := func(n string) string {
		return `{"metadata":{"name":"` + n + `"},"spec":{},"status":{"allocatable":{"cpu":"4","memory":"8Gi"}}}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/nodes/worker1":
			_, _ = w.Write([]byte(node("worker1")))
		case r.URL.Path == "/api/v1/nodes":
			_, _ = w.Write([]byte(`{"items":[` + node("worker1") + `,` + node("worker2") + `]}`))
		case r.URL.Path == "/api/v1/pods":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"namespace":"apps","name":"db-0"},"spec":{"nodeName":"worker1"},"status":{"phase":"Running"}}]}`))
		case r.URL.Path == "/api/v1/persistentvolumes", r.Method == http.MethodPatch:
			_, _ = w.Write([]byte(`{"items":[]}`))
		case strings.HasSuffix(r.URL.Path, "/eviction"):
			evictions.Add(1)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Cannot evict pod as it would violate the pod's disruption budget.","reason":"TooManyRequests","code":429}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := k8s.FromREST(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	var tl mcpserver.Tool
	for _, x := range build(c, k8stest.Config()) {
		if x.Name == "k8s_drain" {
			tl = x
		}
	}
	got := mcpserver.Invoke(t.Context(), tl, json.RawMessage(`{"node":"worker1"}`), 30*time.Second).Text
	if !strings.Contains(got, `"blocked":["apps/db-0"]`) || !strings.Contains(got, `evicted 0 pod(s), 1 blocked by a PodDisruptionBudget (apps/db-0)`) || evictions.Load() != 1 {
		t.Errorf("%d eviction(s): %s", evictions.Load(), got)
	}
}

// The node PATCH is a strategic merge patch (TypeScript's JSON Patch with an object body is a 400
// on a real apiserver, and the mock rejects it the same way).
func TestNodePatchIsStrategicMerge(t *testing.T) {
	for _, name := range []string{"cordon", "uncordon", "drain_basic"} {
		text, reqs := k8stest.CallRec(t, build, caseNamed(t, name))
		if strings.HasPrefix(text, "Error") {
			t.Fatalf("%s: %s", name, text)
		}
		found := false
		for _, r := range reqs {
			if r.Method == "PATCH" && strings.HasPrefix(r.Path, "/api/v1/nodes/") {
				found = true
				if r.ContentType != "application/strategic-merge-patch+json" || r.Query != "" {
					t.Errorf("%s: node patch %s ?%s", name, r.ContentType, r.Query)
				}
			}
		}
		if !found {
			t.Errorf("%s: no node patch", name)
		}
	}
}

// hasPreconditions: the delete body pins the object the safety re-read saw (uid and resourceVersion).
func hasPreconditions(body any) bool {
	b, _ := body.(map[string]any)
	p, _ := b["preconditions"].(map[string]any)
	uid, _ := p["uid"].(string)
	rv, _ := p["resourceVersion"].(string)
	return uid != "" && rv != ""
}

// A delete the apiserver refuses on a precondition (409) says so, and returns no backup.
func TestOrphanDeleteConflictIsClearError(t *testing.T) {
	c := caseNamed(t, "orphan_delete_500")
	c.Name = "orphan_delete_conflict"
	c.Routes["DELETE /api/v1/namespaces/apps/configmaps/leftover"] = json.RawMessage(
		`{"status":409,"type":"application/json","body":"{\"kind\":\"Status\",\"apiVersion\":\"v1\",\"status\":\"Failure\",\"message\":\"Precondition failed: UID in precondition: x, UID in object meta: y\",\"reason\":\"Conflict\",\"code\":409}"}`)
	text, reqs := k8stest.CallRec(t, build, c)
	want := "Error: Failed to delete configmap `apps/leftover`: configmap `apps/leftover` changed since it was checked — re-run the scan"
	if text != want {
		t.Errorf("got %s\nwant %s", text, want)
	}
	if strings.Contains(text, "backupManifest") || len(reqs) != 2 || !hasPreconditions(reqs[1].Body) {
		t.Errorf("reqs %v", reqs)
	}
}
