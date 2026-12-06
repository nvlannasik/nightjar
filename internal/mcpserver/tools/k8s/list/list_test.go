package list

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/k8stest"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Fixtures in testdata/ are API wire JSON. Each <name>.expected.json is what the TypeScript
// handler printed (JSON.stringify of its result) when run against a mock apiserver serving the
// same fixture, so the Go output is compared with TypeScript's own, not with Go's.

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func expected(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".expected.json"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(b), "\n")
}

// seed decodes a fixture (a List or a single object) into the objects for a fake clientset.
func seed(t *testing.T, name string) []runtime.Object {
	t.Helper()
	obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(fixture(t, name), nil, nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if !meta.IsListType(obj) {
		return []runtime.Object{obj}
	}
	objs, err := meta.ExtractList(obj)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

func testConfig() mcpserver.Config {
	return mcpserver.Config{K8sListLimit: 100, UpstreamTimeout: 30 * time.Second}
}

func find(t *testing.T, c *k8s.Clients, cfg mcpserver.Config, name string) mcpserver.Tool {
	t.Helper()
	for _, tl := range Tools(c, cfg) {
		if tl.Name == name {
			return tl
		}
	}
	t.Fatalf("no tool %s", name)
	return mcpserver.Tool{}
}

// run is what the transport does with a handler result: marshal it, or "Error: <message>".
func run(t *testing.T, tl mcpserver.Tool, args mcpserver.Args) string {
	t.Helper()
	v, err := tl.Handle(context.Background(), args)
	if err != nil {
		return "Error: " + err.Error()
	}
	b, err := response.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestListToolsShape(t *testing.T) {
	ns := mcpserver.Args{"namespace": "default"}
	rows := []struct {
		tool, fixture string
		args          mcpserver.Args
	}{
		{"k8s_list_namespaces", "namespaces", nil}, {"k8s_list_nodes", "nodes", nil},
		{"k8s_list_deployments", "deployments", ns}, {"k8s_list_statefulsets", "statefulsets", ns},
		{"k8s_list_daemonsets", "daemonsets", ns}, {"k8s_list_replicasets", "replicasets", ns},
		{"k8s_list_pvs", "pvs", nil}, {"k8s_list_storageclasses", "storageclasses", nil},
		{"k8s_list_network_policies", "networkpolicies", ns}, {"k8s_list_pdbs", "pdbs", ns},
		{"k8s_list_jobs", "jobs", ns}, {"k8s_list_cronjobs", "cronjobs", ns},
		{"k8s_list_services", "services", ns}, {"k8s_list_ingresses", "ingresses", ns},
		{"k8s_list_hpas", "hpas", ns}, {"k8s_list_pvcs", "pvcs", ns},
		{"k8s_list_resource_quotas", "resourcequotas", ns}, {"k8s_list_service_accounts", "serviceaccounts", ns},
		{"k8s_list_configmaps", "configmaps", ns}, {"k8s_list_secrets", "secrets", ns},
		{"k8s_get_endpoints", "endpoints", mcpserver.Args{"service": "orders-api", "namespace": "default"}},
		{"k8s_get_endpoints", "endpoints_empty", mcpserver.Args{"service": "lonely", "namespace": "default"}},
	}
	for _, r := range rows {
		t.Run(r.tool+"/"+r.fixture, func(t *testing.T) {
			c := &k8s.Clients{Kube: fake.NewClientset(seed(t, r.fixture)...)}
			got := run(t, find(t, c, testConfig(), r.tool), r.args)
			if want := expected(t, r.fixture); got != want {
				t.Errorf("\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func TestNamespaceDefaultsToDefault(t *testing.T) {
	objs := seed(t, "deployments") // all in "default"
	c := &k8s.Clients{Kube: fake.NewClientset(objs...)}
	got := run(t, find(t, c, testConfig(), "k8s_list_deployments"), mcpserver.Args{})
	if got != expected(t, "deployments") {
		t.Errorf("omitted namespace did not read \"default\": %s", got)
	}
	// only the "default" namespace is listed, not the others
	other := fake.NewClientset(seed(t, "services")...)
	if got := run(t, find(t, &k8s.Clients{Kube: other}, testConfig(), "k8s_list_services"), mcpserver.Args{"namespace": "nope"}); got != "[]" {
		t.Errorf("another namespace answered %s", got)
	}
}

func TestListSecretsNeverReturnsValues(t *testing.T) {
	c := &k8s.Clients{Kube: fake.NewClientset(seed(t, "secrets")...)}
	got := run(t, find(t, c, testConfig(), "k8s_list_secrets"), mcpserver.Args{"namespace": "default"})
	// "c3VwZXItc2VjcmV0LXZhbHVl" is base64 of "super-secret-value"; the others are the other values.
	for _, v := range []string{"c3VwZXItc2VjcmV0LXZhbHVl", "super-secret-value", "YWRtaW4=", "Q0VSVA==", "S0VZ", "Q0VSVA", "S0VZ"} {
		if strings.Contains(got, v) {
			t.Errorf("a Secret value byte sequence %q reached the result: %s", v, got)
		}
	}
	if !strings.Contains(got, `"keys":["password","username"]`) {
		t.Errorf("keys missing: %s", got)
	}
}

func TestUnavailableClientFailsPerCall(t *testing.T) {
	c := k8s.Unavailable(errors.New("unable to load kubeconfig"))
	got := run(t, find(t, c, testConfig(), "k8s_list_namespaces"), nil)
	if got != "Error: Failed to list namespaces: unable to load kubeconfig" {
		t.Errorf("got %q", got)
	}
}

// server answers GET <path> with testdata/<file>.json; anything else is the Status the TS mock sent.
func server(t *testing.T, routes map[string]string, onReq func(*http.Request)) *k8s.Clients {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if onReq != nil {
			onReq(r)
		}
		w.Header().Set("Content-Type", "application/json")
		file, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"no mock for ` + r.URL.Path + `","reason":"NotFound","code":404}`))
			return
		}
		if r.URL.Path == "/apis" && strings.Contains(r.Header.Get("Accept"), "apidiscovery.k8s.io") {
			// a >=1.30 apiserver: aggregated discovery, where an unavailable APIService is a Stale version
			w.Header().Set("Content-Type", "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList")
			_, _ = w.Write([]byte(`{"kind":"APIGroupDiscoveryList","apiVersion":"apidiscovery.k8s.io/v2","metadata":{},"items":[` +
				`{"metadata":{"name":"metrics.k8s.io"},"versions":[{"version":"v1beta1","freshness":"Stale"}]}]}`))
			return
		}
		_, _ = w.Write(fixture(t, file))
	}))
	t.Cleanup(srv.Close)
	c, err := k8s.FromREST(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConfigMapAndSecretListsSendLimitAndTimeout(t *testing.T) {
	var query string
	c := server(t, map[string]string{
		"/api/v1/namespaces/default/configmaps": "configmaps_page",
		"/api/v1/namespaces/default/secrets":    "secrets_page",
	}, func(r *http.Request) { query = r.URL.Query().Encode() })
	cfg := testConfig()
	cfg.K8sListLimit = 2
	for tool, want := range map[string]string{
		"k8s_list_configmaps": expected(t, "configmaps_page"),
		"k8s_list_secrets":    expected(t, "secrets_page"),
	} {
		got := run(t, find(t, c, cfg, tool), mcpserver.Args{"namespace": "default"})
		if got != want {
			t.Errorf("%s\n got: %s\nwant: %s", tool, got, want)
		}
		if query != "limit=2&timeout=30s&timeoutSeconds=30" {
			t.Errorf("%s sent query %q", tool, query)
		}
	}
}

func TestDiscoveryAndGenericRead(t *testing.T) {
	routes := map[string]string{
		"/api": "api_versions", "/api/v1": "api_v1", "/apis": "apis", "/apis/apps/v1": "apis_apps_v1",
		"/apis/helm.toolkit.fluxcd.io/v2":                                         "apis_helm",
		"/apis/helm.toolkit.fluxcd.io/v2/helmreleases":                            "helmreleases",
		"/apis/helm.toolkit.fluxcd.io/v2/namespaces/flux-system/helmreleases":     "helmreleases",
		"/apis/helm.toolkit.fluxcd.io/v2/namespaces/flux-system/helmreleases/web": "helmrelease_web",
		"/apis/apps/v1/namespaces/default/deployments/orders-api":                 "deployment_orders",
		"/apis/networking.k8s.io/v1":                                              "apis_netv1",
		"/apis/networking.k8s.io/v1/namespaces/default/networkpolicies/allow-db":  "netpol_allow_db",
		"/api/v1/namespaces/default/limitranges/lr":                               "limitrange_lr",
		"/apis/apps/v1/namespaces/default/deployments/nullts":                     "deployment_nullts",
		"/api/v1/pods":                                    "pod_list",
		"/apis/rbac.authorization.k8s.io/v1":              "apis_rbac",
		"/apis/rbac.authorization.k8s.io/v1/clusterroles": "cluster_roles",
		"/api/v1/namespaces/default/endpoints/orders-api": "endpoints",
	}
	c := server(t, routes, nil)
	const hr = "helm.toolkit.fluxcd.io/v2"
	rows := []struct {
		name, tool string
		args       mcpserver.Args
	}{
		{"api_resources", "k8s_list_api_resources", nil},
		{"get_list_helm", "k8s_get_resource", mcpserver.Args{"api_version": hr, "kind": "HelmRelease"}},
		{"get_list_helm_ns", "k8s_get_resource", mcpserver.Args{"api_version": hr, "kind": "HelmRelease", "namespace": "flux-system"}},
		{"get_one_helm", "k8s_get_resource", mcpserver.Args{"api_version": hr, "kind": "HelmRelease", "name": "web", "namespace": "flux-system"}},
		{"get_one_deploy_default_ns", "k8s_get_resource", mcpserver.Args{"api_version": "apps/v1", "kind": "Deployment", "name": "orders-api"}},
		{"get_list_pods", "k8s_get_resource", mcpserver.Args{"api_version": "v1", "kind": "Pod"}},
		{"get_list_clusterroles", "k8s_get_resource", mcpserver.Args{"api_version": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole"}},
		{"get_netpol", "k8s_get_resource", mcpserver.Args{"api_version": "networking.k8s.io/v1", "kind": "NetworkPolicy", "name": "allow-db", "namespace": "default"}},
		{"get_limitrange", "k8s_get_resource", mcpserver.Args{"api_version": "v1", "kind": "LimitRange", "name": "lr", "namespace": "default"}},
		{"get_deploy_nullts", "k8s_get_resource", mcpserver.Args{"api_version": "apps/v1", "kind": "Deployment", "name": "nullts", "namespace": "default"}},
		{"get_unserved_version", "k8s_get_resource", mcpserver.Args{"api_version": "apps/v2", "kind": "Deployment", "name": "x"}},
		{"get_unknown_kind", "k8s_get_resource", mcpserver.Args{"api_version": "apps/v1", "kind": "Nope", "name": "x"}},
		{"get_missing_object", "k8s_get_resource", mcpserver.Args{"api_version": "apps/v1", "kind": "Deployment", "name": "ghost", "namespace": "default"}},
		{"endpoints_missing", "k8s_get_endpoints", mcpserver.Args{"service": "nope", "namespace": "default"}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if got, want := run(t, find(t, c, testConfig(), r.tool), r.args), expected(t, r.name); got != want {
				t.Errorf("\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

// TestEmptyNamespaceLikeTS: a model sends namespace "" and TypeScript asked the apiserver for
// /namespaces//<kind>, which answers with its own error; listing the whole cluster instead would
// be a false answer. Expected files are TypeScript's (see k8stest).
func TestEmptyNamespaceLikeTS(t *testing.T) { k8stest.Run(t, Tools) }
