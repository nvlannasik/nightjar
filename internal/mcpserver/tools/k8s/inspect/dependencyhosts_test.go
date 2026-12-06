package inspect

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

var testServices = map[string]bool{"postgresql/postgresql": true, "sample-apps/orders-api": true, "monitoring/jaeger": true, "sample-apps/postgres": true}

func TestUserinfoIsStrippedBeforeAnythingParsesTheValue(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://app:s3cret@postgresql.postgresql:5432/db": "postgres://postgresql.postgresql:5432/db",
		"redis://:pw@redis-master.redis:6379":                 "redis://redis-master.redis:6379",
		"plain-value":                                         "plain-value",
	} {
		if got := stripUserinfo(in); got != want {
			t.Errorf("%q -> %q", in, got)
		}
	}
}

func TestHostsInURLsHostPortCommaListsNoIPsNoNonHosts(t *testing.T) {
	for in, want := range map[string][]string{
		"postgres://app:s3cret@postgresql.postgresql:5432/db": {"postgresql.postgresql"},
		"orders-api:8080":                                 {"orders-api"},
		"kafka-0.kafka:9092,kafka-1.kafka:9092":           {"kafka-0.kafka", "kafka-1.kafka"},
		"10.0.0.12:5432":                                  {},
		"http://jaeger.monitoring.svc.cluster.local:4318": {"jaeger.monitoring.svc.cluster.local"},
		"disable":           {"disable"}, // a bare word IS a candidate; matchHost decides
		"!!! 123":           {},
		"http://host:99999": {}, // new URL throws on a port out of range
	} {
		if got := hostsIn(in); !reflect.DeepEqual(got, want) {
			t.Errorf("hostsIn(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestMatchHostForms(t *testing.T) {
	svc := func(ns, name string) hostMatch { return hostMatch{"service", ns, name} }
	rows := []struct {
		host    string
		hostish bool
		want    hostMatch
	}{
		{"orders-api", true, svc("sample-apps", "orders-api")},
		{"postgresql.postgresql", false, svc("postgresql", "postgresql")},
		{"postgresql.postgresql.svc.cluster.local", false, svc("postgresql", "postgresql")},
		{"payments.billing.svc.cluster.local", false, hostMatch{Kind: "unresolved"}},
		{"api.stripe.com", false, hostMatch{Kind: "external"}},
		{"postgres", false, hostMatch{}}, // DB_TYPE=postgres beside a Service named postgres: not a host-ish name
		{"disable", true, hostMatch{}},
	}
	for _, r := range rows {
		if got := matchHost(r.host, "sample-apps", testServices, r.hostish); got != r.want {
			t.Errorf("matchHost(%q, %v) = %+v, want %+v", r.host, r.hostish, got, r.want)
		}
	}
}

func parseContainers(t *testing.T, s string) []containerEnv {
	t.Helper()
	var cs []containerEnv
	if err := json.Unmarshal([]byte(s), &cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestEnvDepsLiteralConfigMapKeyRefEnvFromSecretsNeverResolvedValuesNeverReturned(t *testing.T) {
	cms := map[string]map[string]string{"sample-apps/app-config": {"CACHE_HOST": "redis-master.redis", "MODE": "fast"}}
	services := map[string]bool{"redis/redis-master": true}
	for k := range testServices {
		services[k] = true
	}
	cs := parseContainers(t, `[{"env":[
		{"name":"DATABASE_URL","value":"postgres://app:s3cret@postgresql.postgresql:5432/db"},
		{"name":"DB_SSL_MODE","value":"disable"},
		{"name":"DB_TYPE","value":"postgres"},
		{"name":"ORDERS_HOST","value":"orders-api"},
		{"name":"STRIPE_URL","value":"https://api.stripe.com/v1"},
		{"name":"PAYMENTS_URL","value":"http://payments.billing.svc.cluster.local"},
		{"name":"OTEL_EXPORTER_OTLP_ENDPOINT","value":"http://jaeger.monitoring.svc.cluster.local:4318"},
		{"name":"DB_PASSWORD","valueFrom":{"secretKeyRef":{"name":"s","key":"k"}}}],
	 "envFrom":[{"configMapRef":{"name":"app-config"}},{"secretRef":{"name":"app-secrets"}}]}]`)
	deps := envDeps(cs, "sample-apps", services, cms)
	wantDeps := []dependency{
		{"postgresql", "postgresql", "DATABASE_URL", "app"},
		{"orders-api", "sample-apps", "ORDERS_HOST", "app"},
		{"jaeger", "monitoring", "OTEL_EXPORTER_OTLP_ENDPOINT", "telemetry"},
		{"redis-master", "redis", "CACHE_HOST", "app"},
	}
	if !reflect.DeepEqual(deps.DependsOn, wantDeps) {
		t.Errorf("dependsOn %+v", deps.DependsOn)
	}
	if want := []hostVia{{"api.stripe.com", "STRIPE_URL"}}; !reflect.DeepEqual(deps.ExternalHosts, want) {
		t.Errorf("external %+v", deps.ExternalHosts)
	}
	if want := []hostVia{{"payments.billing.svc.cluster.local", "PAYMENTS_URL"}}; !reflect.DeepEqual(deps.Unresolved, want) {
		t.Errorf("unresolved %+v", deps.Unresolved)
	}
	b, _ := json.Marshal(deps)
	for _, leak := range []string{"s3cret", "disable", "fast"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("%q leaked into %s", leak, b)
		}
	}
}

func TestEnvDepsWithRefusedConfigMapsStillReadsLiteralEnv(t *testing.T) {
	cs := parseContainers(t, `[{"env":[{"name":"DB_HOST","value":"postgresql.postgresql"}],"envFrom":[{"configMapRef":{"name":"x"}}]}]`)
	if deps := envDeps(cs, "sample-apps", testServices, nil); len(deps.DependsOn) != 1 {
		t.Errorf("%+v", deps)
	}
}

func TestConfigMapRefsListsEveryReferencedConfigMapOnceNeverASecret(t *testing.T) {
	cs := parseContainers(t, `[{"env":[{"name":"A","valueFrom":{"configMapKeyRef":{"name":"cfg","key":"a"}}}],
		"envFrom":[{"configMapRef":{"name":"cfg"}},{"configMapRef":{"name":"other"}},{"secretRef":{"name":"s"}}]}]`)
	if got, want := configMapRefs(cs, "ns1"), []string{"ns1/cfg", "ns1/other"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
}
