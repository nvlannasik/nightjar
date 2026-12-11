package gates

import (
	"encoding/json"
	"strings"
	"testing"
)

func hub(running string) string {
	return `[{"name":"cloudflared-deployment","containers":[{"name":"cloudflared","image":` + mustJSON(running) + `}]}]`
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func propose(image, running string) string {
	return NoOpImageRefusal("k8s_set_image", map[string]any{"name": "cloudflared-deployment", "container": "cloudflared", "image": image}, hub(running))
}

// C03 on the agus backend: busybox:1.36 proposed for a container already running busybox:1.36.
func TestNoOpImage(t *testing.T) {
	l := `[{"name":"settlement-worker","containers":[{"name":"worker","image":"busybox:1.36"}]},{"name":"other","containers":[{"name":"app","image":"nginx:alpine"}]}]`
	why := NoOpImageRefusal("k8s_set_image", map[string]any{"name": "settlement-worker", "image": "busybox:1.36"}, l)
	if !strings.Contains(why, "already running") || !strings.Contains(why, "the fix names a DIFFERENT tag") {
		t.Fatal(why)
	}
	if NoOpImageRefusal("k8s_set_image", map[string]any{"name": "settlement-worker", "image": "busybox:1.37"}, l) != "" {
		t.Fatal("a genuine change passes")
	}
	for _, a := range []string{"k8s_rollout_restart", "k8s_scale", "k8s_set_resources", "k8s_delete_pod"} {
		if NoOpImageRefusal(a, map[string]any{"name": "settlement-worker", "image": "busybox:1.36"}, l) != "" {
			t.Fatal(a)
		}
	}
	for _, bad := range []string{"", "Error: upstream unavailable", "[]", "{}", `[{"name":"elsewhere"}]`} {
		if NoOpImageRefusal("k8s_set_image", map[string]any{"name": "settlement-worker", "image": "busybox:1.36"}, bad) != "" {
			t.Fatal(bad)
		}
	}
}

func TestNoOpImageContainerScoping(t *testing.T) {
	two := `[{"name":"api","containers":[{"name":"app","image":"repo:v1"},{"name":"sidecar","image":"repo:v2"}]}]`
	if NoOpImageRefusal("k8s_set_image", map[string]any{"name": "api", "container": "app", "image": "repo:v2"}, two) != "" {
		t.Fatal("v2 is on the sidecar: a real change to app")
	}
	if NoOpImageRefusal("k8s_set_image", map[string]any{"name": "api", "container": "app", "image": "repo:v1"}, two) == "" {
		t.Fatal("v1 is already on app")
	}
	// A13: a container name that matches nothing must not hide a no-op
	l := `[{"name":"reporter","containers":[{"name":"reporter","image":"curlimages/curl:8.5.0"}]}]`
	if NoOpImageRefusal("k8s_set_image", map[string]any{"name": "reporter", "container": "curl", "image": "curlimages/curl:8.5.0"}, l) == "" {
		t.Fatal("invented container name")
	}
}

// Live 2026-10-22: `cloudflare/cloudflared:latest` running, `docker.io/cloudflare/cloudflared:latest` proposed.
func TestNoOpImageSpellings(t *testing.T) {
	same := [][2]string{
		{"docker.io/cloudflare/cloudflared:latest", "cloudflare/cloudflared:latest"},
		{"cloudflare/cloudflared:latest", "index.docker.io/cloudflare/cloudflared:latest"},
		{"docker.io/library/nginx:latest", "nginx"},
		{"nginx:latest", "library/nginx"},
	}
	for _, p := range same {
		if propose(p[0], p[1]) == "" {
			t.Errorf("%v is one image", p)
		}
	}
	diff := [][2]string{
		{"ghcr.io/cloudflare/cloudflared:latest", "cloudflare/cloudflared:latest"},
		{"cloudflare/cloudflared:2024.10.0", "cloudflare/cloudflared:latest"},
		{"cloudflare/cloudflared@sha256:abc", "cloudflare/cloudflared:latest"},
		{"localhost:5000/nginx", "nginx"},
	}
	for _, p := range diff {
		if got := propose(p[0], p[1]); got != "" {
			t.Errorf("%v is a real change: %q", p, got)
		}
	}
}

// Benchmark A05, 2026-09-23: cpu: 64 cannot be scheduled on a 12-core node, answered with cpu_request=64.
const recommend = `[{"kind":"deployment","namespace":"bench-a05","workload":"batch-runner","container":"runner","replicas":1,"flags":["no_data"],` +
	`"current":{"cpuRequest":"64","memoryRequest":"64Mi","cpuLimit":null,"memoryLimit":"128Mi"},"observed":{"note":"no cadvisor samples in the window"}}]`

func TestNoOpResources(t *testing.T) {
	set := func(p map[string]any, rec string) string { return NoOpResourcesRefusal("k8s_set_resources", p, rec) }
	if why := set(map[string]any{"name": "batch-runner", "namespace": "bench-a05", "cpu_request": "64"}, recommend); !strings.Contains(why, "already configured with (cpu_request=64)") {
		t.Fatal(why)
	}
	for name, p := range map[string]map[string]any{
		"real change":         {"name": "batch-runner", "cpu_request": "500m"},
		"one real of two":     {"name": "batch-runner", "cpu_request": "500m", "memory_limit": "128Mi"},
		"nothing to compare":  {"name": "batch-runner", "cpu_limit": "2"},
		"64m is not 64":       {"name": "batch-runner", "cpu_request": "64m"},
		"workload not listed": {"name": "absent", "cpu_request": "64"},
	} {
		if got := set(p, recommend); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
	rec := `[{"workload":"w","container":"c","current":{"cpuRequest":"1"}}]`
	if set(map[string]any{"name": "w", "cpu_request": "1000m"}, rec) == "" {
		t.Fatal("1000m equals 1")
	}
	if set(map[string]any{"name": "w", "cpu_request": "1"}, "Error: upstream down") != "" || NoOpResourcesRefusal("k8s_scale", map[string]any{"name": "batch-runner", "cpu_request": "64"}, recommend) != "" {
		t.Fatal("unreadable input and other actions refuse nothing")
	}
}
