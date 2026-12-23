package vm

import (
	"github.com/nvlannasik/nightjar/pkg/redact"
	"strings"
	"testing"
)

// The hand-written TS assertions (journal.test.ts, tools.test.ts); the goldens cover the breadth.
func TestUnitNameAndRedactTSAssertions(t *testing.T) {
	for in, want := range map[string]string{"kubelet": "kubelet.service", "etcd.service": "etcd.service", "var-lib.mount": "var-lib.mount"} {
		if got, ok := UnitName(in); !ok || got != want {
			t.Errorf("UnitName(%q) = %q,%v", in, got, ok)
		}
	}
	for _, in := range []string{"--all", "../etc/passwd", "a b"} {
		if _, ok := UnitName(in); ok {
			t.Errorf("UnitName(%q) accepted", in)
		}
	}
	raw := "level=info token=abc123 user=bob\nAuthorization: Bearer abcdefghijklmnop\npull https://robot:s3cr3t@registry.example/v2/"
	out := redact.Secrets(raw)
	for _, leaked := range []string{"abc123", "abcdefghijklmnop", "s3cr3t"} {
		if strings.Contains(out, leaked) {
			t.Errorf("%q leaked: %s", leaked, out)
		}
	}
	if !strings.Contains(out, "token=[REDACTED] user=bob") || !strings.Contains(out, "https://robot:[REDACTED]@registry.example") {
		t.Errorf("the rest of the line must stay: %s", out)
	}
}

func TestPickHostTSAssertions(t *testing.T) {
	s := func(v string) *string { return &v }
	both := []SnapshotCandidate{
		{HostPlace: HostPlace{Cluster: s("dev"), Node: s("worker1")}, Name: "worker1"},
		{HostPlace: HostPlace{Cluster: s("stg"), Node: s("worker1")}, Name: "stg.worker1"},
	}
	if h, _ := PickHost(both, "worker1", "stg", "dev"); h == nil || h.Name != "stg.worker1" {
		t.Errorf("stg: %v", h)
	}
	if h, amb := PickHost(both, "worker1", "", "dev"); h != nil || len(amb) != 2 {
		t.Errorf("unbound and two hosts must be ambiguous, never a guess: %v %v", h, amb)
	}
	if h, amb := PickHost(nil, "x", "", "dev"); h != nil || amb != nil {
		t.Errorf("nothing matches: %v %v", h, amb)
	}
}
