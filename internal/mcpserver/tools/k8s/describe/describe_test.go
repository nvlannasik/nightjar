package describe

import (
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/k8stest"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// The container prints a Date in a template literal in its own zone, which is UTC.
func TestMain(m *testing.M) {
	time.Local = time.UTC
	os.Exit(m.Run())
}

// TestCases runs testdata/cases.json: each .expected.json is what the TypeScript handler printed
// for the same case (see k8stest).
func TestCases(t *testing.T) { k8stest.Run(t, Tools) }

func js(t *testing.T, v any) string {
	t.Helper()
	b, err := response.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func contains(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s\n  lacks %s", got, w)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestPodDetailSurfacesTheTerminationReasonAndExitCode(t *testing.T) {
	d := shapePod(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-abc", Namespace: "payment"},
		Spec: corev1.PodSpec{NodeName: "worker1", Containers: []corev1.Container{
			{Name: "api", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"memory": resource.MustParse("512Mi")}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, QOSClass: corev1.PodQOSBurstable, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "api", Ready: false, RestartCount: 5, Image: "repo/api:v1",
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off 5m0s"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}},
		}}},
	})
	c := d.Containers[0]
	if c.State != "Waiting: CrashLoopBackOff — back-off 5m0s" || c.LastState != "Terminated: OOMKilled (exit 137)" || c.Restarts != 5 || d.QOSClass != "Burstable" {
		t.Errorf("%+v", c)
	}
	// config, not usage: requests absent, limits as set
	contains(t, js(t, d.Resources), `[{"name":"api","limits":{"memory":"512Mi"}}]`)
}

func TestNodeDetailReportsConditionsAndTaintsNoUsage(t *testing.T) {
	d := shapeNode(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker2", Labels: map[string]string{"node-role.kubernetes.io/worker": ""}},
		Spec:       corev1.NodeSpec{Unschedulable: true, Taints: []corev1.Taint{{Key: "node.kubernetes.io/memory-pressure", Effect: "NoSchedule"}}},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: "Ready", Status: "True"}, {Type: "MemoryPressure", Status: "True", Reason: "KubeletHasInsufficientMemory"}},
			Capacity:   corev1.ResourceList{"memory": resource.MustParse("16Gi")}, Allocatable: corev1.ResourceList{"memory": resource.MustParse("15Gi")},
			NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.30.2"},
		},
	})
	if !d.Unschedulable || d.KubeletVersion != "v1.30.2" || d.Conditions[1].Status != "True" {
		t.Errorf("%+v", d)
	}
	if got := js(t, d.Taints); got != `["node.kubernetes.io/memory-pressure=:NoSchedule"]` {
		t.Error(got)
	}
	if got := js(t, d.Roles); got != `["worker"]` {
		t.Error(got)
	}
}

func TestEventsNewestFirstAndCapped(t *testing.T) {
	at := func(s string) metav1.Time { v, _ := time.Parse(time.RFC3339, s); return metav1.Time{Time: v} }
	evts := shapeEvents([]corev1.Event{
		{Type: "Normal", Reason: "Scheduled", LastTimestamp: at("2026-07-25T10:00:00Z")},
		{Type: "Warning", Reason: "BackOff", Message: "Back-off restarting", Count: 9, LastTimestamp: at("2026-07-25T10:05:00Z")},
		{Type: "Warning", Reason: "Unhealthy", LastTimestamp: at("2026-07-25T10:02:00Z")},
	}, 2)
	if len(evts) != 2 || evts[0].Reason != "BackOff" || evts[0].Count != 9 || evts[1].Reason != "Unhealthy" {
		t.Errorf("%+v", evts)
	}
}

// The cause of a stuck Terminating is a metadata field and nothing else: which controller still
// holds a finalizer, and whether the grace period has even elapsed.
func TestTerminatingPodCarriesTheFieldsThatSayWhy(t *testing.T) {
	del := metav1.Time{Time: time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)}
	d := shapePod(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "app", DeletionTimestamp: &del, Finalizers: []string{"external-attacher/driver-longhorn-io"}},
		Spec:       corev1.PodSpec{NodeName: "w1", TerminationGracePeriodSeconds: ptr(int64(30))},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	})
	contains(t, js(t, d), `"deletionTimestamp":"2026-09-15T10:00:00.000Z","terminationGracePeriodSeconds":30,"finalizers":["external-attacher/driver-longhorn-io"]`)
}

// Absent, not null: every describe_pod response would otherwise pay for three dead fields.
func TestPodNotBeingDeletedCarriesNoneOfThoseKeys(t *testing.T) {
	d := shapePod(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "app"}, Spec: corev1.PodSpec{NodeName: "w1"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}})
	got := js(t, d)
	for _, k := range []string{"deletionTimestamp", "terminationGracePeriodSeconds", "finalizers"} {
		if strings.Contains(got, k) {
			t.Errorf("%s should be absent: %s", k, got)
		}
	}
}

// No finalizer means nothing is blocking deletion: a different answer from "we could not tell".
func TestTerminatingPodWithNoFinalizerReportsAnEmptyList(t *testing.T) {
	del := metav1.Time{Time: time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)}
	d := shapePod(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "app", DeletionTimestamp: &del}, Status: corev1.PodStatus{Phase: corev1.PodRunning}})
	contains(t, js(t, d), `"finalizers":[]`)
}

func TestInvalidArgumentsAreRefusedBeforeAnyRead(t *testing.T) {
	for tool, want := range map[string]string{
		"k8s_describe_pod":  "pod_name: Too small: expected string to have >=1 characters",
		"k8s_describe_node": "name: Too small: expected string to have >=1 characters",
	} {
		if got := k8stest.CallRaw(t, Tools, tool, `{"pod_name":"","name":""}`); !strings.HasSuffix(got, want) {
			t.Errorf("%s: %q", tool, got)
		}
	}
}
