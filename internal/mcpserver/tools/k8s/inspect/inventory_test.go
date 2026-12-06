package inspect

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/response"
)

func decode[T any](t *testing.T, s string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func baseInventory(t *testing.T) inventoryInput {
	return inventoryInput{
		namespaces: []string{"sample-apps", "kube-system", "empty"},
		deployments: decode[[]workloadObj](t, `[
			{"metadata":{"namespace":"sample-apps","name":"storefront","labels":{"helm.toolkit.fluxcd.io/name":"storefront","helm.toolkit.fluxcd.io/namespace":"flux-app","helm.sh/chart":"storefront-0.3.1"}},
			 "spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"web","image":"ghcr.io/x/storefront:1.4.2","env":[{"name":"SECRET","value":"s3cret"}]}]}}},"status":{"readyReplicas":1}},
			{"metadata":{"namespace":"kube-system","name":"coredns"},"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"c","image":"coredns:1.11"}]}}},"status":{"readyReplicas":1}}]`),
		statefulsets: decode[[]workloadObj](t, `[{"metadata":{"namespace":"sample-apps","name":"db","labels":{"kustomize.toolkit.fluxcd.io/name":"apps","kustomize.toolkit.fluxcd.io/namespace":"flux-system"}},
			"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"pg","image":"postgres:16"}]}}},"status":{"readyReplicas":1}}]`),
		cronjobs: decode[[]cronObj](t, `[{"metadata":{"namespace":"sample-apps","name":"nightly","labels":{"app.kubernetes.io/managed-by":"Helm","helm.sh/chart":"jobs-1.0.0"}},
			"spec":{"schedule":"0 2 * * *","jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"j","image":"busybox:1.36"}]}}}}}}]`),
		services:       decode[[]serviceObj](t, `[{"metadata":{"namespace":"sample-apps","name":"storefront"},"spec":{"type":"ClusterIP","ports":[{"port":80,"protocol":"TCP","targetPort":3000}]}}]`),
		ingresses:      decode[[]ingressObj](t, `[{"metadata":{"namespace":"sample-apps","name":"storefront"},"spec":{"rules":[{"host":"shop.example.com"}]}}]`),
		kustomizations: decode[[]kustomizationObj](t, `[{"metadata":{"name":"apps","namespace":"flux-system"},"spec":{"path":"./apps/dev"}}]`),
		configMaps:     map[string]map[string]string{}, // undefined in TypeScript: read, none found
		complete:       true,
	}
}

func nsOf(inv inventory, name string) nsRow {
	for _, n := range inv.Namespaces {
		if n.Name == name {
			return n
		}
	}
	return nsRow{}
}

func workloadOf(n nsRow, name string) workloadRow {
	for _, w := range n.Workloads {
		if w.Name == name {
			return w
		}
	}
	return workloadRow{}
}

func jsonOf2(v any) string { b, _ := response.Marshal(v); return string(b) }

func TestEveryOwnerTypeIsReadWithTheGitOpsGuardsOwnReader(t *testing.T) {
	inv := shapeInventory(baseInventory(t))
	ns := nsOf(inv, "sample-apps")
	hr := workloadOf(ns, "storefront").Managed
	if hr.Type != "helmrelease" || hr.Name != "storefront" || *hr.Namespace != "flux-app" || hr.Chart != "storefront-0.3.1" {
		t.Errorf("hr %+v", hr)
	}
	ks := workloadOf(ns, "db").Managed
	if ks.Type != "kustomization" || ks.Name != "apps" || *ks.Namespace != "flux-system" || ks.Path != "./apps/dev" {
		t.Errorf("ks %+v", ks)
	}
	if h := workloadOf(ns, "nightly").Managed; h.Type != "helm" || h.Chart != "jobs-1.0.0" {
		t.Errorf("helm %+v", h)
	}
	core := nsOf(inv, "kube-system")
	if core.Workloads[0].Managed.Type != "unmanaged" || !core.System {
		t.Errorf("core %+v", core)
	}
}

func TestCountsImagesPortsHostsSchedulesAndNothingFromEnv(t *testing.T) {
	inv := shapeInventory(baseInventory(t))
	ns := nsOf(inv, "sample-apps")
	sf := workloadOf(ns, "storefront")
	if sf.Kind != "Deployment" || *sf.Ready != 1 || *sf.Desired != 2 || !reflect.DeepEqual(sf.Images, []string{"ghcr.io/x/storefront:1.4.2"}) {
		t.Errorf("%+v", sf)
	}
	if want := (serviceRow{"storefront", "ClusterIP", []string{}, []string{"80/TCP→3000"}}); !reflect.DeepEqual(ns.Services, []serviceRow{want}) {
		t.Errorf("%+v", ns.Services)
	}
	if want := (ingressRow{"storefront", []string{"shop.example.com"}, []backend{}}); !reflect.DeepEqual(ns.Ingresses, []ingressRow{want}) {
		t.Errorf("%+v", ns.Ingresses)
	}
	if got := workloadOf(ns, "nightly").Schedule; got != "0 2 * * *" {
		t.Errorf("schedule %q", got)
	}
	if s := jsonOf2(inv); strings.Contains(s, "s3cret") || strings.Contains(s, "SECRET") {
		t.Errorf("env leaked: %s", s)
	}
}

func TestANamespaceWithNothingDeployedIsListedWithEmptyArraysNotDropped(t *testing.T) {
	empty := nsOf(shapeInventory(baseInventory(t)), "empty")
	if empty.Workloads == nil || empty.Services == nil || empty.Ingresses == nil || len(empty.Workloads)+len(empty.Services)+len(empty.Ingresses) != 0 {
		t.Errorf("%+v", empty)
	}
}

func TestUnreadableKustomizationsLeaveThePathAbsentNeverGuessed(t *testing.T) {
	in := baseInventory(t)
	in.kustomizations = nil
	ks := workloadOf(nsOf(shapeInventory(in), "sample-apps"), "db").Managed
	if ks.Type != "kustomization" || ks.Path != "" {
		t.Errorf("%+v", ks)
	}
}

func TestSystemNamespacesSortLastAndCompleteFalseSurvives(t *testing.T) {
	in := baseInventory(t)
	in.complete = false
	inv := shapeInventory(in)
	if want := (invScanned{3, false, true}); inv.Scanned != want {
		t.Errorf("%+v", inv.Scanned)
	}
	if inv.Namespaces[len(inv.Namespaces)-1].Name != "kube-system" {
		t.Errorf("%v", inv.Namespaces)
	}
}

// The live cluster's full inventory was 16 379 chars and the agent compacts every tool result to
// 8000: an overview would have lost namespaces from its middle while reading as complete.
func TestTheOverviewIsOneLinePerWorkloadOwnerIncluded(t *testing.T) {
	in := baseInventory(t)
	ov := overviewOf(shapeInventory(in))
	var ns overviewNs
	for _, n := range ov.Namespaces {
		if n.Name == "sample-apps" {
			ns = n
		}
	}
	for _, line := range []string{"Deployment storefront — helmrelease flux-app/storefront", "StatefulSet db — kustomization flux-system/apps", "CronJob nightly — helm"} {
		if !contains(ns.Workloads, line) {
			t.Errorf("missing %q in %v", line, ns.Workloads)
		}
	}
	if !reflect.DeepEqual(ns.Hosts, []string{"shop.example.com"}) {
		t.Errorf("hosts %v", ns.Hosts)
	}
	s := jsonOf2(ov)
	if strings.Contains(s, "ghcr.io") || strings.Contains(s, "80/TCP") || !strings.Contains(ov.Detail, "namespace") {
		t.Errorf("%s", s)
	}
	if want := (invScanned{3, true, true}); ov.Scanned != want {
		t.Errorf("%+v", ov.Scanned)
	}
}

func relInventory(t *testing.T) inventoryInput {
	svc := func(ns, name, sel string) string {
		s := ""
		if sel != "" {
			s = `,"selector":` + sel
		}
		return `{"metadata":{"namespace":"` + ns + `","name":"` + name + `"},"spec":{"type":"ClusterIP","ports":[{"port":80}]` + s + `}}`
	}
	dep := func(ns, name, labels string) string {
		return `{"metadata":{"namespace":"` + ns + `","name":"` + name + `"},"spec":{"replicas":1,"template":{"metadata":{"labels":` + labels + `},"spec":{"containers":[{"image":"x:1"}]}}},"status":{"readyReplicas":1}}`
	}
	return inventoryInput{
		namespaces:  []string{"a", "b"},
		deployments: decode[[]workloadObj](t, "["+dep("a", "web", `{"app":"web","tier":"fe"}`)+","+dep("a", "api", `{"app":"api"}`)+","+dep("b", "web", `{"app":"web","tier":"fe"}`)+"]"),
		cronjobs:    decode[[]cronObj](t, `[{"metadata":{"namespace":"a","name":"job","labels":{}},"spec":{"schedule":"* * * * *","jobTemplate":{"spec":{"template":{"metadata":{"labels":{"app":"web"}},"spec":{"containers":[{"image":"j:1"}]}}}}}}]`),
		services:    decode[[]serviceObj](t, "["+svc("a", "web", `{"app":"web"}`)+","+svc("a", "strict", `{"app":"web","tier":"be"}`)+","+svc("a", "external", "")+"]"),
		ingresses: decode[[]ingressObj](t, `[{"metadata":{"namespace":"a","name":"in"},"spec":{"defaultBackend":{"service":{"name":"web"}},"rules":[
			{"host":"shop.example.com","http":{"paths":[{"backend":{"service":{"name":"web"}}},{"backend":{"service":{"name":"api"}}},{"backend":{"service":{"name":"web"}}}]}},
			{"http":{"paths":[{"backend":{"service":{"name":"api"}}}]}}]}}]`),
		kustomizations: []kustomizationObj{}, configMaps: map[string]map[string]string{}, complete: true,
	}
}

func TestServesEveryPairMustMatchSameNamespaceNeverACronJob(t *testing.T) {
	a := nsOf(shapeInventory(relInventory(t)), "a")
	serves := map[string][]string{}
	for _, s := range a.Services {
		serves[s.Name] = s.Serve
	}
	if !reflect.DeepEqual(serves["web"], []string{"web"}) { // b/web carries the same labels and must not appear; the CronJob neither
		t.Errorf("web %v", serves["web"])
	}
	if len(serves["strict"]) != 0 || len(serves["external"]) != 0 { // tier=be is not satisfied by tier=fe; no selector, no edge
		t.Errorf("%v", serves)
	}
}

func TestBackendsEachPathWithItsHostStarForNoHostDeduplicated(t *testing.T) {
	a := nsOf(shapeInventory(relInventory(t)), "a")
	want := []backend{{"*", "web"}, {"shop.example.com", "web"}, {"shop.example.com", "api"}, {"*", "api"}}
	if !reflect.DeepEqual(a.Ingresses[0].Backends, want) {
		t.Errorf("%+v", a.Ingresses[0].Backends)
	}
}

func TestTheOverviewCarriesNoRelations(t *testing.T) {
	s := jsonOf2(overviewOf(shapeInventory(relInventory(t))))
	if strings.Contains(s, "serves") || strings.Contains(s, "backends") {
		t.Errorf("%s", s)
	}
}

func depInventory(t *testing.T) inventoryInput {
	return inventoryInput{
		namespaces: []string{"sample-apps"},
		deployments: decode[[]workloadObj](t, `[{"metadata":{"name":"orders-api","namespace":"sample-apps","labels":{}},
			"spec":{"replicas":2,"template":{"metadata":{"labels":{"app":"orders-api"}},"spec":{"containers":[{"image":"ghcr.io/x/orders-api:1.0",
				"env":[{"name":"DATABASE_URL","value":"postgres://app:s3cret@postgresql.postgresql:5432/db"}],"envFrom":[{"configMapRef":{"name":"orders-config"}}]}]}}},"status":{"readyReplicas":2}}]`),
		services:       decode[[]serviceObj](t, `[{"metadata":{"name":"orders-api","namespace":"sample-apps"},"spec":{"selector":{"app":"orders-api"},"ports":[{"port":80}]}}]`),
		kustomizations: decode[[]kustomizationObj](t, `[{"metadata":{"name":"apps","namespace":"flux-app"},"spec":{"path":"./apps/dev"},"status":{"lastAppliedRevision":"main@sha1:aca660bbecc28f4088c4648db952e1bbdd915c16"}}]`),
		configMaps:     map[string]map[string]string{"sample-apps/orders-config": {"CACHE_HOST": "redis-master.redis"}},
		allServices:    []string{"sample-apps/orders-api", "postgresql/postgresql", "redis/redis-master"},
		complete:       true,
	}
}

func TestAWorkloadCarriesItsConfiguredDependenciesAndNoEnvValue(t *testing.T) {
	inv := shapeInventory(depInventory(t))
	w := inv.Namespaces[0].Workloads[0]
	want := []dependency{{"postgresql", "postgresql", "DATABASE_URL", "app"}, {"redis-master", "redis", "CACHE_HOST", "app"}}
	if !reflect.DeepEqual(w.DependsOn, want) || strings.Contains(jsonOf2(inv), "s3cret") || !inv.Scanned.ConfigMaps {
		t.Errorf("%+v", w.DependsOn)
	}
}

func TestFluxAppliedRevisionsAreReportedOncePerKustomization(t *testing.T) {
	want := []fluxRevision{{"flux-app/apps", "main@sha1:aca660bbecc28f4088c4648db952e1bbdd915c16"}}
	if got := shapeInventory(depInventory(t)).FluxRevision; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestARefusedConfigMapReadLiteralEnvStillResolvesAndScannedSaysSo(t *testing.T) {
	in := depInventory(t)
	in.configMaps = nil
	inv := shapeInventory(in)
	if inv.Scanned.ConfigMaps || len(inv.Namespaces[0].Workloads[0].DependsOn) != 1 {
		t.Errorf("%+v", inv)
	}
}

func TestPortTextFollowsTheJavaScriptComparison(t *testing.T) {
	tcp, udp := "TCP", "UDP"
	for _, r := range []struct {
		port   int
		proto  *string
		target string
		want   string
	}{
		{80, &tcp, `80`, "80/TCP"},
		{80, nil, `3000`, "80/TCP→3000"},
		{53, &udp, `"dns"`, "53/UDP→dns"},
		{80, &tcp, `"80"`, "80/TCP→80"}, // a string is never === the number
		{80, &tcp, ``, "80/TCP"},
	} {
		if got := portText(r.port, r.proto, json.RawMessage(r.target)); got != r.want {
			t.Errorf("%+v -> %q", r, got)
		}
	}
}
