package k8s

import (
	"testing"
	"time"
)

func TestProvenance(t *testing.T) {
	created := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		labels, ann map[string]string
		want        ManagedBy
	}{
		{"flux wins over helm", map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps"}, map[string]string{"meta.helm.sh/release-name": "r"}, ManagedFlux},
		{"helm", nil, map[string]string{"meta.helm.sh/release-name": "r"}, ManagedHelm},
		{"none", map[string]string{"app": "x"}, nil, ManagedNone},
	}
	for _, c := range cases {
		if got := ProvenanceOf(c.labels, c.ann, created).ManagedBy; got != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
	}
	if p := ProvenanceOf(nil, nil, created); p.CreatedAt != "2026-11-01T00:00:00.000Z" {
		t.Errorf("createdAt %q", p.CreatedAt)
	}
	if p := ProvenanceOf(nil, nil, time.Time{}); p.CreatedAt != "" {
		t.Errorf("zero time gave %q", p.CreatedAt)
	}
}

func TestAgeInDays(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC).UnixMilli()
	if d, ok := AgeInDays("2026-11-01T00:00:00.000Z", now); !ok || d != 9 {
		t.Errorf("got %d %v", d, ok)
	}
	for _, bad := range []string{"", "nope"} {
		if _, ok := AgeInDays(bad, now); ok {
			t.Errorf("%q measured", bad)
		}
	}
	if d, ok := AgeInDays("2026-11-11T00:00:00.000Z", now); !ok || d != -1 { // Math.floor(-0.5): the day before, not 0
		t.Errorf("a future timestamp: %d %v", d, ok)
	}
}
