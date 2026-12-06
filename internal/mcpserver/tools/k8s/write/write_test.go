package write

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/k8stest"
)

// build is the write tools under the configuration the TypeScript outputs were generated with:
// ALLOWED_REMEDIATION_NAMESPACES=apps, MAX_SCALE_DELTA=5, MIN_ORPHAN_AGE_DAYS=14, the clock at 2026-12-01T12:00:00Z.
func build(c *k8s.Clients, cfg mcpserver.Config) []mcpserver.Tool {
	cfg.AllowedNamespaces, cfg.MaxScaleDelta, cfg.MinOrphanAgeDays = []string{"apps"}, 5, 14
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return toolsAt(c, cfg, func() time.Time { return fixed })
}

// TestCases runs testdata/cases.json: each .expected.json is what the TypeScript handler printed
// and each .requests.json the requests it sent the mock apiserver (see k8stest).
func TestCases(t *testing.T) { k8stest.Run(t, build) }

func caseNamed(t *testing.T, name string) k8stest.Case {
	t.Helper()
	for _, c := range k8stest.Cases(t) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no case %s", name)
	return k8stest.Case{}
}

func mutating(reqs []k8stest.Request) []k8stest.Request {
	var out []k8stest.Request
	for _, r := range reqs {
		if r.Method != "GET" {
			out = append(out, r)
		}
	}
	return out
}

// Every write tool refuses a namespace outside the allowlist, and a protected one, before it
// sends a single request, not even a read.
func TestWriteToolsRefuseOutsideAllowlist(t *testing.T) {
	calls := map[string]mcpserver.Args{
		"k8s_rollout_restart": {"name": "web"},
		"k8s_rollout_undo":    {"name": "web", "to_revision": 1.0},
		"k8s_set_image":       {"name": "web", "kind": "deployment", "image": "x:1"},
		"k8s_set_resources":   {"name": "web", "kind": "deployment", "memory_limit": "1Gi"},
		"k8s_scale":           {"name": "web", "kind": "deployment", "replicas": 1.0},
		"k8s_delete_pod":      {"pod": "web-abc"},
		"flux_reconcile":      {"name": "web"},
		"k8s_delete_orphan":   {"name": "leftover", "kind": "configmap"},
	}
	for tool, args := range calls {
		for ns, want := range map[string]string{
			"other":       `Namespace "other" is not in ALLOWED_REMEDIATION_NAMESPACES (apps)`,
			"kube-system": `Namespace "kube-system" is protected and can never be targeted by write tools`,
			"flux-system": `Namespace "flux-system" is protected and can never be targeted by write tools`,
		} {
			full := mcpserver.Args{"namespace": ns}
			for k, v := range args {
				full[k] = v
			}
			text, reqs := k8stest.CallRec(t, build, k8stest.Case{Name: tool, Tool: tool, Args: full})
			if text != "Error: "+want {
				t.Errorf("%s in %s: got %q", tool, ns, text)
			}
			if len(reqs) != 0 {
				t.Errorf("%s in %s sent %d request(s), want none: %v", tool, ns, len(reqs), reqs)
			}
		}
	}
	if len(calls) != 8 {
		t.Fatal("a write tool is missing from this table")
	}
}

func TestScaleToZeroNeedsQuarantine(t *testing.T) {
	blocked, reqs := k8stest.CallRec(t, build, caseNamed(t, "scale_zero_blocked"))
	if !strings.HasPrefix(blocked, "Error: Scaling to zero is blocked") || !strings.Contains(blocked, "quarantine=true") {
		t.Errorf("got %s", blocked)
	}
	if m := mutating(reqs); len(m) != 0 {
		t.Errorf("a refused scale-to-zero wrote: %v", m)
	}
	ok, reqs := k8stest.CallRec(t, build, caseNamed(t, "scale_zero_quarantine"))
	if !strings.Contains(ok, `"newReplicas":0`) {
		t.Errorf("got %s", ok)
	}
	if m := mutating(reqs); len(m) != 1 || !reflect.DeepEqual(m[0].Body, map[string]any{"spec": map[string]any{"replicas": 0.0}}) {
		t.Errorf("want one patch of replicas 0, got %v", m)
	}
	// quarantine relaxes the zero block and nothing else: not the GitOps verdict
	c := caseNamed(t, "scale_flux_real")
	c.Args["replicas"], c.Args["quarantine"] = 0.0, true
	if text, reqs := k8stest.CallRec(t, build, c); !strings.Contains(text, "managed by Flux HelmRelease") || len(mutating(reqs)) != 0 {
		t.Errorf("quarantine on a Flux workload: %s %v", text, reqs)
	}
}

func TestRolloutUndoPatchTestsRevision(t *testing.T) {
	_, reqs := k8stest.CallRec(t, build, caseNamed(t, "undo_to_2_from_3"))
	m := mutating(reqs)
	if len(m) != 1 || m[0].Method != "PATCH" || m[0].ContentType != "application/json-patch+json" {
		t.Fatalf("want one JSON patch, got %v", m)
	}
	ops := m[0].Body.([]any)
	want := map[string]any{"op": "test", "path": "/metadata/annotations/deployment.kubernetes.io~1revision", "value": "3"}
	if len(ops) != 2 || !reflect.DeepEqual(ops[0], want) || ops[1].(map[string]any)["op"] != "replace" {
		t.Errorf("the test op must come first: %v", ops)
	}
	// without from_revision there is nothing to test against
	_, reqs = k8stest.CallRec(t, build, caseNamed(t, "undo_to_2_no_from"))
	if ops := mutating(reqs)[0].Body.([]any); len(ops) != 1 || ops[0].(map[string]any)["op"] != "replace" {
		t.Errorf("no test op expected: %v", ops)
	}
}

// Every write tool with dry_run: true sends no write that persists: each mutating request
// carries the server-side dry run (dryRun=All; an eviction carries it in its deleteOptions), and
// a GitOps preview, a refusal, a cordon or an uncordon sends none.
func TestDryRunChangesNothing(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range k8stest.Cases(t) {
		if d, _ := c.Args.Bool("dry_run"); !d {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			text, reqs := k8stest.CallRec(t, build, c)
			seen[c.Tool] = true
			for _, r := range mutating(reqs) {
				if r.Query != "dryRun=All" && !evictionDryRun(r) {
					t.Errorf("%s %s?%s would persist (reply %s)", r.Method, r.Path, r.Query, text)
				}
			}
		})
	}
	for _, tl := range build(nil, k8stest.Config()) {
		if !seen[tl.Name] {
			t.Errorf("no dry-run case for %s", tl.Name)
		}
	}
}

func TestEveryWriteToolIsMarkedWrite(t *testing.T) {
	for _, tl := range build(nil, k8stest.Config()) {
		if !tl.Write || !strings.HasPrefix(tl.Description, "[WRITE]") {
			t.Errorf("%s: write=%v description %.20q", tl.Name, tl.Write, tl.Description)
		}
	}
}

// The schema refuses a kind the tool cannot take before the handler runs (a DaemonSet has no replicas).
func TestSchemaRefusesBadKind(t *testing.T) {
	for _, call := range []struct{ tool, args string }{
		{"k8s_scale", `{"namespace":"apps","name":"web","kind":"daemonset","replicas":1}`},
		{"k8s_rollout_restart", `{"namespace":"apps","name":"web","kind":"job"}`},
		{"k8s_set_image", `{"namespace":"apps","name":"web","image":"x"}`},
	} {
		got := k8stest.CallRaw(t, build, call.tool, call.args)
		if !strings.HasPrefix(got, "Error: invalid arguments for "+call.tool+": ") {
			t.Errorf("%s: %s", call.tool, got)
		}
	}
}

// A name that is not one path segment must never be read as another path (a guard bypass).
func TestNamesAreOneSegment(t *testing.T) {
	for _, name := range []string{"../../../api/v1/namespaces/kube-system/secrets/x", "a/b", ".."} {
		c := k8stest.Case{Name: "x", Tool: "k8s_rollout_restart", Args: mcpserver.Args{"namespace": "apps", "name": name}}
		text, reqs := k8stest.CallRec(t, build, c)
		if !strings.HasPrefix(text, "Error: Failed to rollout-restart") || len(reqs) != 0 {
			t.Errorf("%q: %s, %d requests", name, text, len(reqs))
		}
	}
}

// With no usable kubeconfig the arguments are still checked first, then the call fails alone.
func TestNoClientFailsPerCall(t *testing.T) {
	tl := toolsAt(k8s.Unavailable(errors.New("no kubeconfig")), mcpserver.Config{AllowedNamespaces: []string{"apps"}}, time.Now)[0]
	if tl.Name != "k8s_rollout_restart" {
		t.Fatal(tl.Name)
	}
	got := mcpserver.Invoke(t.Context(), tl, json.RawMessage(`{"namespace":"apps","name":"web"}`), time.Second).Text
	if got != "Error: Failed to rollout-restart deployment `apps/web`: no kubeconfig" {
		t.Errorf("got %s", got)
	}
	got = mcpserver.Invoke(t.Context(), tl, json.RawMessage(`{"namespace":"other","name":"web"}`), time.Second).Text
	if !strings.Contains(got, "not in ALLOWED_REMEDIATION_NAMESPACES") {
		t.Errorf("got %s", got)
	}
}

// ---- ports of handlers/remediation.test.ts ----

// "resourceChanges maps provided fields to {field,from,to}, from current or (unset)"
func TestResourceChanges(t *testing.T) {
	cur := parseResources(json.RawMessage(`{"requests":{"cpu":"100m"},"limits":{"memory":"512Mi"}}`))
	got := resourceChanges(cur, resourceFields{CPURequest: "250m", MemoryLimit: "1Gi", CPULimit: "1"})
	want := []gitOpsChange{{"requests.cpu", "100m", "250m"}, {"limits.cpu", "(unset)", "1"}, {"limits.memory", "512Mi", "1Gi"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	got = resourceChanges(parseResources(nil), resourceFields{MemoryRequest: "256Mi"})
	if !reflect.DeepEqual(got, []gitOpsChange{{"requests.memory", "(unset)", "256Mi"}}) {
		t.Errorf("got %v", got)
	}
}

func containers(names ...string) []container {
	var out []container
	for _, n := range names {
		img := n + ":v1"
		out = append(out, container{Name: n, Image: &img})
	}
	return out
}

// "findContainer auto-resolves when container omitted and workload has one container"
func TestFindContainerAutoResolves(t *testing.T) {
	c, err := findContainer(containers("auth"), "", "deployment ns/app")
	if err != nil || c.Name != "auth" {
		t.Errorf("got %v, %v", c, err)
	}
}

// "findContainer refuses omitted container on multi-container workloads, listing names"
func TestFindContainerRefusesAmbiguity(t *testing.T) {
	_, err := findContainer(containers("auth", "sidecar"), "", "deployment ns/app")
	if err == nil || !strings.Contains(err.Error(), "auth, sidecar") || !strings.Contains(err.Error(), "specify") {
		t.Errorf("got %v", err)
	}
}

// "findContainer rejects a wrong name, listing what exists"
func TestFindContainerRejectsWrongName(t *testing.T) {
	_, err := findContainer(containers("auth"), "dev-auth-svc-be", "deployment ns/app")
	if err == nil || !strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "has: auth") {
		t.Errorf("got %v", err)
	}
}

func patchContainer(t *testing.T, p map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(p)
	var back struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []map[string]any `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &back); err != nil || len(back.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("patch %s: %v", raw, err)
	}
	return back.Spec.Template.Spec.Containers[0]
}

// "only provided resource values enter the patch"
func TestOnlyProvidedResourceValuesEnterThePatch(t *testing.T) {
	got := patchContainer(t, resourcesPatch("api", resourceFields{MemoryLimit: "1Gi"}))
	want := map[string]any{"name": "api", "resources": map[string]any{"limits": map[string]any{"memory": "1Gi"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

// "requests and limits are grouped correctly"
func TestRequestsAndLimitsAreGrouped(t *testing.T) {
	got := patchContainer(t, resourcesPatch("api", resourceFields{CPURequest: "250m", MemoryRequest: "256Mi", MemoryLimit: "1Gi"}))
	want := map[string]any{"requests": map[string]any{"cpu": "250m", "memory": "256Mi"}, "limits": map[string]any{"memory": "1Gi"}}
	if !reflect.DeepEqual(got["resources"], want) {
		t.Errorf("got %v", got)
	}
}

// "findRecreatingOwner: controller-owned pods resolve, naked/Job pods do not"
func TestFindRecreatingOwner(t *testing.T) {
	if o := findRecreatingOwner([]ownerRef{{"ReplicaSet", "app-5ccd7547bb", true}}); o == nil || o.Name != "app-5ccd7547bb" {
		t.Errorf("got %v", o)
	}
	for name, owners := range map[string][]ownerRef{
		"naked pod":          {},
		"no owners":          nil,
		"a Job":              {{"Job", "backup", true}},
		"non-controller ref": {{"ReplicaSet", "x", false}},
	} {
		if o := findRecreatingOwner(owners); o != nil {
			t.Errorf("%s: got %v", name, o)
		}
	}
}

func rs(uid, rev, image string) replicaSet {
	var r replicaSet
	raw := `{"metadata":{"annotations":{"deployment.kubernetes.io/revision":"` + rev + `"},"ownerReferences":[{"controller":true,"kind":"Deployment","uid":"` + uid + `"}]},` +
		`"spec":{"template":{"metadata":{"labels":{"app":"w","pod-template-hash":"abc123"}},"spec":{"containers":[{"name":"c","image":"` + image + `"}]}}}}`
	_ = json.Unmarshal([]byte(raw), &r)
	return r
}

// "pickRevision: the owned ReplicaSet with that revision, never another Deployment's"
func TestPickRevision(t *testing.T) {
	items := []replicaSet{rs("other", "1", "x:1"), rs("me", "1", "w:1"), rs("me", "2", "w:2")}
	got := pickRevision(items, "me", 1)
	if got == nil || !strings.Contains(string(got.Spec.Template), `"w:1"`) {
		t.Errorf("got %v", got)
	}
	if pickRevision(items, "me", 3) != nil {
		t.Error("a revision GC'd by revisionHistoryLimit is nil, not a guess")
	}
}

// "templateForUndo drops pod-template-hash and keeps everything else, without mutating its input"
func TestTemplateForUndo(t *testing.T) {
	src := rs("me", "1", "w:1").Spec.Template
	before := string(src)
	got, err := templateForUndo(src)
	if err != nil {
		t.Fatal(err)
	}
	if labels := got["metadata"].(map[string]any)["labels"]; !reflect.DeepEqual(labels, map[string]any{"app": "w"}) {
		t.Errorf("labels %v", labels)
	}
	if c := got["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any); c["image"] != "w:1" {
		t.Errorf("container %v", c)
	}
	if string(src) != before || !strings.Contains(string(src), "pod-template-hash") {
		t.Error("the input was mutated")
	}
}

// "undoPatchBody: the revision test op only when from_revision is given, and first"
func TestUndoPatchBody(t *testing.T) {
	tmpl := map[string]any{"spec": map[string]any{"containers": []any{}}}
	replace := map[string]any{"op": "replace", "path": "/spec/template", "value": tmpl}
	if got := undoPatchBody(tmpl, nil); !reflect.DeepEqual(got, []any{replace}) {
		t.Errorf("got %v", got)
	}
	four := 4
	test := map[string]any{"op": "test", "path": "/metadata/annotations/deployment.kubernetes.io~1revision", "value": "4"}
	if got := undoPatchBody(tmpl, &four); !reflect.DeepEqual(got, []any{test, replace}) {
		t.Errorf("got %v", got)
	}
}

// "rolloutUndo: ... a failed test op names the move" (the status codes and wording that mean it)
func TestIsFailedRevisionTest(t *testing.T) {
	status := func(code int32, msg string) error {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Code: code, Message: msg}}
	}
	for _, c := range []struct {
		err  error
		want bool
	}{
		{status(422, "testing value /metadata/annotations/deployment.kubernetes.io~1revision failed: test failed"), true},
		{status(409, "Operation cannot be fulfilled: test failed"), true},
		{status(422, "spec.template is invalid"), false},
		{status(500, "test failed"), false},
		{errors.New("test failed"), false},
	} {
		if got := isFailedRevisionTest(c.err); got != c.want {
			t.Errorf("%v: got %v", c.err, got)
		}
	}
}

// client-node never retries; client-go retries a 500/429 that carries Retry-After, and a write the
// apiserver answered that way may already have committed. Every request must go out exactly once.
func retryServer(t *testing.T, body string) (*k8s.Clients, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && body != "" {
			w.WriteHeader(200)
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"etcd unavailable","reason":"InternalError","code":500}`))
	}))
	t.Cleanup(srv.Close)
	c, err := k8s.FromREST(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c, &n
}

func TestRequestsAreNeverRetried(t *testing.T) {
	// (a) a raw write through a tool: the read answers, the PATCH gets 500 + Retry-After
	c, n := retryServer(t, `{"metadata":{},"spec":{"replicas":2}}`)
	var tl mcpserver.Tool
	for _, x := range build(c, k8stest.Config()) {
		if x.Name == "k8s_scale" {
			tl = x
		}
	}
	got := mcpserver.Invoke(t.Context(), tl, json.RawMessage(`{"namespace":"apps","name":"web","kind":"deployment","replicas":3}`), 30*time.Second).Text
	if got != "Error: Failed to scale deployment `apps/web`: etcd unavailable" || n.Load() != 2 {
		t.Errorf("raw write: %q after %d requests, want the error after 2 (GET + one PATCH)", got, n.Load())
	}
	// (b) a typed-client write
	c, n = retryServer(t, "")
	if err := c.Kube.CoreV1().Pods("apps").Delete(t.Context(), "p", metav1.DeleteOptions{}); err == nil || n.Load() != 1 {
		t.Errorf("typed delete: %v after %d requests, want 1", err, n.Load())
	}
	// (c) a read
	c, n = retryServer(t, "")
	if _, err := c.Kube.CoreV1().Pods("apps").Get(t.Context(), "p", metav1.GetOptions{}); err == nil || n.Load() != 1 {
		t.Errorf("read: %v after %d requests, want 1", err, n.Load())
	}
}
