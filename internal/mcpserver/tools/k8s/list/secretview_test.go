package list

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// A Secret read through k8s_get_resource (one object or a list) never carries a value: not the
// base64 form, not the decoded form, not the copy kubectl apply keeps in an annotation.
func TestGetResourceNeverReturnsSecretValues(t *testing.T) {
	c := server(t, map[string]string{
		"/api":                               "api_versions",
		"/api/v1":                            "api_v1_secrets",
		"/api/v1/namespaces/apps/secrets/db": "secret_db",
		"/api/v1/namespaces/apps/secrets":    "secret_list",
	}, nil)
	tl := find(t, c, testConfig(), "k8s_get_resource")
	values := []string{"aHVudGVyMmh1bnRlcjI=", "hunter2hunter2", "c3VwZXJ1c2Vy", "superuser"}

	one := run(t, tl, mcpserver.Args{"api_version": "v1", "kind": "Secret", "name": "db", "namespace": "apps"})
	for _, v := range values {
		if strings.Contains(one, v) {
			t.Fatalf("value %q leaked: %s", v, one)
		}
	}
	for _, want := range []string{
		`"kind":"Secret"`, `"name":"db"`, `"type":"Opaque"`, `"keys":["password","username"]`,
		`"kubectl.kubernetes.io/last-applied-configuration":"[REDACTED]"`, `"app":"db"`, secretNote,
	} {
		if !strings.Contains(one, want) {
			t.Errorf("missing %s in %s", want, one)
		}
	}
	if strings.HasPrefix(one, "Error") {
		t.Fatal(one)
	}

	list := run(t, tl, mcpserver.Args{"api_version": "v1", "kind": "Secret", "namespace": "apps"})
	for _, v := range values {
		if strings.Contains(list, v) {
			t.Fatalf("value %q leaked from the list: %s", v, list)
		}
	}
	if !strings.Contains(list, `"db"`) {
		t.Errorf("list lost the Secret's name: %s", list)
	}
}
