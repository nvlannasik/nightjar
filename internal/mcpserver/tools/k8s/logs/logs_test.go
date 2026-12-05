package logs

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/k8stest"
)

// TestCases runs testdata/cases.json: each .expected.json is what the TypeScript handler printed
// for the same case (see k8stest). The mock apiserver only answers a log read whose container,
// tailLines, previous and sinceSeconds are the ones the TypeScript handler sent.
func TestCases(t *testing.T) { k8stest.Run(t, Tools) }

type cstat struct {
	name     string
	ready    bool
	restarts int32
}

func pod(cs []cstat, annotation string, init ...string) *corev1.Pod {
	p := &corev1.Pod{}
	if annotation != "" {
		p.Annotations = map[string]string{"kubectl.kubernetes.io/default-container": annotation}
	}
	for _, c := range cs {
		p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: c.name})
		p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{Name: c.name, Ready: c.ready, RestartCount: c.restarts})
	}
	for _, n := range init {
		p.Spec.InitContainers = append(p.Spec.InitContainers, corev1.Container{Name: n})
	}
	return p
}

func TestSingleContainerPodIsNotThisFunctionsBusiness(t *testing.T) {
	if pickContainer(pod([]cstat{{"app", false, 5}}, ""), false) != nil {
		t.Error("expected nil")
	}
}

// The sidecar pattern: the main container is fine and the proxy beside it fails readiness.
func TestNotReadyContainerWinsOverTheDefaultAndTheFirst(t *testing.T) {
	r := pickContainer(pod([]cstat{{"app", true, 0}, {"envoy", false, 0}}, "app"), false)
	if r.container != "envoy" || !slices.Equal(r.otherContainers, []string{"app"}) || !regexp.MustCompile("not ready").MatchString(r.because) {
		t.Errorf("%+v", r)
	}
}

func TestPreviousReadsTheContainerThatActuallyRestarted(t *testing.T) {
	r := pickContainer(pod([]cstat{{"app", false, 0}, {"migrator", true, 4}}, ""), true)
	if r.container != "migrator" || !regexp.MustCompile("restarted 4 time").MatchString(r.because) {
		t.Errorf("%+v", r)
	}
}

func TestNothingFailingTheDefaultContainerAnnotationThenTheFirst(t *testing.T) {
	// Verbatim shape of loki-0 in this cluster, checked live on 2026-09-28.
	if got := pickContainer(pod([]cstat{{"loki", true, 0}, {"loki-sc-rules", true, 0}}, "loki"), false).container; got != "loki" {
		t.Error(got)
	}
	two := []cstat{{"a", true, 0}, {"b", true, 0}}
	if got := pickContainer(pod(two, ""), false).container; got != "a" {
		t.Error(got)
	}
	// An annotation naming a container that does not exist is ignored, not trusted.
	if got := pickContainer(pod(two, "gone"), false).container; got != "a" {
		t.Error(got)
	}
}

func TestInitContainersAreListedSeparatelySoTheyCanBeAskedForByName(t *testing.T) {
	r := pickContainer(pod([]cstat{{"a", true, 0}, {"b", true, 0}}, "", "migrate"), false)
	if !slices.Equal(r.initContainers, []string{"migrate"}) || slices.Contains(r.otherContainers, "migrate") {
		t.Errorf("%+v", r)
	}
}

func TestInvalidArgumentsAreRefusedBeforeAnyRead(t *testing.T) {
	for args, want := range map[string]string{
		`{"pod_name":""}`:                    "pod_name: Too small: expected string to have >=1 characters",
		`{"pod_name":"x","tail_lines":0}`:    "tail_lines: Too small: expected number to be >0",
		`{"pod_name":"x","since_seconds":0}`: "since_seconds: Too small: expected number to be >0",
	} {
		if got := k8stest.CallRaw(t, Tools, "k8s_get_pod_logs", args); !strings.HasSuffix(got, want) {
			t.Errorf("%s: %q", args, got)
		}
	}
}
