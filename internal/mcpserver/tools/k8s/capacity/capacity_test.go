package capacity

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/k8stest"
)

func build(c *k8s.Clients, cfg mcpserver.Config) []mcpserver.Tool {
	return Tools(c, cfg, http.DefaultClient)
}

// TestCases runs testdata/cases.json: each .expected.json is what the TypeScript handler printed
// when it ran the same case against the same mock apiserver and the same mock Prometheus.
func TestCases(t *testing.T) { k8stest.Run(t, build) }

func call(t *testing.T, name string) string {
	t.Helper()
	for _, c := range k8stest.Cases(t) {
		if c.Name == name {
			return k8stest.Call(t, build, c)
		}
	}
	t.Fatalf("no case %s", name)
	return ""
}

// What the agent's guards read out of k8s_recommend_resources, which fail OPEN (silently) when
// the shape drifts: recommendationRows() takes the array after "recommendations" ("recommendations":[
// then, later, "idleWorkloads":[), each row's flags / current.memoryLimit / recommended.memoryLimit,
// and the quarantine gate matches an idle row's `key` as namespace/Kind/workload exactly.
func TestRecommendShapeTheAgentsGuardsParse(t *testing.T) {
	out := call(t, "recommend_default")
	rows := strings.Index(out, `"recommendations":[`)
	idle := strings.Index(out, `"idleWorkloads":[`)
	if rows < 0 || idle < rows || strings.Contains(out, `"idleWorkloads":null`) || strings.Contains(out, `"flags":null`) {
		t.Fatalf("recommendations at %d, idleWorkloads at %d", rows, idle)
	}
	// the OOMKilled container: flagged, its CURRENT limit and the raised one both present
	worker := `{"kind":"Deployment","namespace":"sample-apps","workload":"settlement-worker","container":"worker","replicas":1,"flags":["oom_killed"`
	if !strings.Contains(out[rows:idle], worker) {
		t.Errorf("oom_killed row missing:\n%s", out)
	}
	for _, want := range []string{`"current":{"cpuRequest":"50m","memoryRequest":"64Mi","cpuLimit":"100m","memoryLimit":"128Mi"}`, `"recommended":{"cpuRequest":"12m","memoryRequest":"111Mi","memoryLimit":"228Mi","cpuLimit":"100m"}`} {
		if !strings.Contains(out[rows:idle], want) {
			t.Errorf("row lacks %s", want)
		}
	}
	// the idle row's key: the exact substring the gate tests for
	if !strings.Contains(out[idle:], `{"key":"sample-apps/Deployment/checkout-gateway","kind":"Deployment","namespace":"sample-apps","workload":"checkout-gateway","replicas":1,"cpuP95Below":"2m"}`) {
		t.Errorf("idle row: %s", out[idle:])
	}
}

func TestInvalidInputIsRefusedBeforeAnyRead(t *testing.T) {
	for _, c := range []struct{ tool, args, want string }{
		{"k8s_recommend_resources", `{"namespace":"Not_A_Namespace"}`, "namespace: Invalid string: must match pattern ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$"},
		{"k8s_recommend_resources", `{"workload":"-bad"}`, "workload: Invalid string: must match pattern ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$"},
		{"k8s_recommend_resources", `{"window":"24 hours"}`, `window: Invalid string: must match pattern ^\d+[mhd]$`},
		{"k8s_find_unused_resources", `{"namespace":"a b"}`, "namespace: Invalid string: must match pattern ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$"},
		{"k8s_node_pods", `{"name":"Worker_1"}`, "name: a node name"},
	} {
		if got := k8stest.CallRaw(t, build, c.tool, c.args); got != "Error: "+c.want {
			t.Errorf("%s %s:\n got %s\nwant Error: %s", c.tool, c.args, got, c.want)
		}
	}
}
